// Copyright (c) 2020-2023 Ozan Hacıbekiroğlu.
// Use of this source code is governed by a MIT License
// that can be found in the LICENSE file.

package gad

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/gad-lang/gad/parser/source"
)

// Bytecode holds the compiled functions and constants.
type Bytecode struct {
	FileSet    *source.FileSet
	Main       *CompiledFunction
	Constants  Array
	Modules    []*ModuleSpec
	NumModules int
	// Builtins are the builtins a module compiled on its own was compiled with
	// — name to index —: a program links it (a `.gadb`) only when each has the
	// same index there (linkModule). Nil for a program.
	Builtins map[string]int
	// Pool is the pool of its constants (CompilerOptions.ConstantsPool): its
	// functions run only by a program of it (ErrForeignFunction); 0, not
	// known
	Pool uint64
}

// Fprint writes constants and instructions to given Writer in a human readable form.
func (bc *Bytecode) Fprint(builtins *Builtins, w io.Writer) {
	_, _ = fmt.Fprintln(w, "Bytecode")
	_, _ = fmt.Fprintf(w, "Modules:%d\n", bc.NumModules)
	bc.putConstants(builtins, w)
	bc.Main.Fprint(builtins, w, bc)
}

func (bc *Bytecode) String() string {
	var buf bytes.Buffer
	bc.Fprint(nil, &buf)
	return buf.String()
}

func (bc *Bytecode) putConstants(builtins *Builtins, w io.Writer) {
	repr := func(v Object) string {
		if o, err := ToRepr(nil, v, PrinterStateOptions{}.WithIndent()); err != nil {
			panic(err)
		} else {
			return o.ToString()
		}
	}
	_, _ = fmt.Fprintf(w, "Constants (%d):\n", len(bc.Constants))
	for i := range bc.Constants {
		c := bc.Constants[i]

		switch t := c.(type) {
		case *CompiledFunction:
			_, _ = fmt.Fprintf(w, "%04d: ", i)

			var b bytes.Buffer
			t.Fprint(builtins, &b, bc)
			str := b.String()
			c := strings.Count(str, "\n")
			_, _ = fmt.Fprint(w, strings.Replace(str, "\n", "\n\t", c-1))
			continue
		}

		_, _ = fmt.Fprintf(w, "%04d: %s\n",
			i, repr(bc.Constants[i]))
	}
}

var (
	_ Object       = (*CompiledFunction)(nil)
	_ CallerObject = (*CompiledFunction)(nil)
	_ Printabler   = (*CompiledFunction)(nil)
)

// CompiledFunction holds the constants and instructions to pass VM.
type CompiledFunction struct {
	FuncName string
	// pool is the pool of the constants its instructions read
	// (Bytecode.Pool); 0, not known
	pool uint64

	AllowMethods bool
	// number of local variabls including parameters NumLocals>=NumParams
	NumLocals    int
	Instructions []byte
	Free         []*ObjectPtr
	Return       *ObjectPtr
	// SourceMap holds the index of instruction and token's position.
	SourceMap map[int]int

	Params Params

	NamedParams NamedParams

	ReturnVars ReturnVars

	// NamedParamsMap is a map of NamedParams with index
	// this value allow to perform named args validation.
	NamedParamsMap map[string]int
	module         *ModuleSpec

	// LocalNames holds debug names for local slots (slot index -> name), used by
	// the debugger to label locals. It is populated by the compiler and may be
	// nil (e.g. for hand-built functions); it round-trips through the encoder.
	LocalNames []string

	// structuralParams memoizes HasStructuralParamTypes: 0=unknown, 1=no, 2=yes.
	// Params are immutable after compilation, so this is computed at most once
	// per shared function instance and read via atomics (accessed concurrently
	// when the same function constant is registered from multiple VMs).
	structuralParams int32

	// Meta is the function's `[k=v, …]` metadata (or nil); read as `fn.@meta`.
	Meta KeyValueArray

	// TypeParams are the function's type parameters (issue #23): each the free
	// variable holding its type — its constraint until bound by `fn[A, B]`.
	TypeParams []FuncTypeParam
	// TypeDeps are the types of its signature computed from its type
	// parameters (`DictType[K, V]`), computed again when it is bound.
	TypeDeps []FuncTypeDep
	// receiverBound: a class's method bound to its types for an instance,
	// which gives `this` itself (ClassInstance.indexGetTyped): not checked
	receiverBound bool
	// typesBound: its type parameters were bound (BindTypes, inferTypes),
	// so a call infers nothing
	typesBound bool
}

// FuncTypeParam is a type parameter of a function: its name and the index of
// the free variable holding its type.
// inferTypes is fn called without type arguments (issue #23): each type
// parameter bound to the type of the first argument whose parameter is it —
// `v T` the argument's type, `xs []T` the type of its items when they all
// have one —, else left its constraint. A type that does not satisfy the
// constraint is left to the argument check, which reports it.
func (o *CompiledFunction) inferTypes(vm *VM, args Args) (*CompiledFunction, error) {
	var (
		types Array
		n     = args.Length()
	)
	for j, p := range o.Params.Items {
		if j >= n || p.Var {
			break
		}
		syms, null := p.TypesSymbols.cutNil()
		if len(syms) != 1 || (j == 0 && p.Name == "this") || (null && args.GetOnly(j) == Nil) {
			continue
		}
		var (
			sym = syms[0]
			arg = args.GetOnly(j)
			i   = o.typeParamIndex(sym)
			t   Object
		)
		if i >= 0 {
			t = vm.ResolveType(arg.Type())
		} else if sym.Scope == ScopeConstant {
			v, err := vm.GetSymbolValue(sym)
			if err != nil {
				return nil, err
			}
			if at, ok := v.(*ArrayType); ok && len(at.Elem) == 1 && len(at.SizeSyms) == 0 {
				if i = o.typeParamIndex(at.Elem[0]); i >= 0 {
					t = itemsType(vm, arg)
				}
			}
		}
		if i < 0 || t == nil || (types != nil && types[i] != nil) {
			continue
		}
		if !typeSatisfies(t, *o.Free[o.TypeParams[i].Free].Value) {
			continue
		}
		if types == nil {
			types = make(Array, len(o.TypeParams))
		}
		types[i] = t
	}
	if types == nil {
		return o, nil
	}
	b, err := o.BindTypes(vm, types)
	if err != nil {
		return nil, err
	}
	return b.(*CompiledFunction), nil
}

// typeParamIndex is the type parameter whose cell sym reads, or -1.
func (o *CompiledFunction) typeParamIndex(sym *SymbolInfo) int {
	if sym.Scope != ScopeFree {
		return -1
	}
	for i, tp := range o.TypeParams {
		if tp.Free == sym.Index {
			return i
		}
	}
	return -1
}

// itemsType is the type of the items of an array when they all have the same
// one; nil otherwise (none, or several).
func itemsType(vm *VM, v Object) (t Object) {
	arr, ok := v.(Array)
	if !ok || len(arr) == 0 {
		return nil
	}
	first := vm.ResolveType(arr[0].Type())
	for _, item := range arr[1:] {
		if !vm.ResolveType(item.Type()).Equal(first) {
			return nil
		}
	}
	return first
}

// typeSatisfies reports whether the type t may be a type parameter
// constrained by c (issue #23): c itself, a type assignable to it, or, for a
// union, to a member of it. Other constraints (interfaces, method interfaces)
// are left to the calls, which check the values.
func typeSatisfies(t, c Object) bool {
	switch ct := c.(type) {
	case *TypeUnion:
		if t.Equal(ct) {
			return true
		}
		if tu, ok := t.(*TypeUnion); ok {
			for _, m := range tu.Types {
				if !typeSatisfies(m, ct) {
					return false
				}
			}
			return true
		}
		for _, m := range ct.Types {
			if typeSatisfies(t, m) {
				return true
			}
		}
		return false
	case ObjectType:
		if ct.Equal(TAny) || t.Equal(ct) {
			return true
		}
		if ot, ok := t.(ObjectType); ok {
			return IsAssignableTo(ot, ct) || IsTypeAssignableTo(ot, ct)
		}
		return false
	}
	return true
}

// typeArgName is a type as a message names it.
func typeArgName(t Object) string {
	if ot, ok := t.(ObjectType); ok {
		return ot.Name()
	}
	return t.ToString()
}

// FuncTypeDep is a type of a generic function's signature computed from its
// type parameters: the free variable holding it, and the free variable holding
// the closure that computes it given the type parameters, in order.
type FuncTypeDep struct {
	Free  int
	Thunk int
}

type FuncTypeParam struct {
	Name string
	Free int
}

// IndexGet implements the function reflection keys:
//
//	fn.@name   — the function name (str)
//	fn.@args   — the positional parameter names (array of str)
//	fn.@nargs  — the named parameter names (array of str)
//	fn.@ret    — the return-type signature (str, e.g. "<int, str>"; "" when none)
//	fn.@meta   — the `[k=v, …]` metadata (a key-value array, empty when none)
func (o *CompiledFunction) IndexGet(vm *VM, index Object) (Object, error) {
	// `fn[A, B]`: the function with its type parameters bound (issue #23)
	if len(o.TypeParams) > 0 {
		if _, isStr := index.(Str); !isStr {
			return o.BindTypes(vm, index)
		}
	}
	switch index.ToString() {
	case "@name":
		return Str(o.FuncName), nil
	case "@args":
		out := make(Array, 0, o.Params.Len())
		for _, p := range o.Params.Items {
			out = append(out, Str(p.Name))
		}
		return out, nil
	case "@nargs":
		out := make(Array, 0, o.NamedParams.Len())
		for _, p := range o.NamedParams.Items {
			out = append(out, Str(p.Name))
		}
		return out, nil
	case "@ret":
		return Str(o.ReturnVars.String()), nil
	case "@meta":
		return metaObject(o.Meta), nil
	}
	return nil, ErrInvalidIndex.NewError(index.ToString())
}

func (o *CompiledFunction) SetModule(m *ModuleSpec) {
	o.module = m
}

func (o *CompiledFunction) GetModule() *ModuleSpec {
	return o.module
}

func (o *CompiledFunction) Name() string {
	return o.FuncName
}

func (*CompiledFunction) Type() ObjectType {
	return TCompiledFunction
}

func (o *CompiledFunction) FullName() string {
	if o.FuncName == "" {
		return ""
	}
	return o.module.Name + "." + o.FuncName
}

func (o *CompiledFunction) HeaderString() string {
	var buf strings.Builder
	buf.WriteString(o.FullName())
	buf.WriteString("(")
	if !o.Params.Empty() {
		buf.WriteString(o.Params.String())
	}

	if o.NamedParams.len > 0 {
		buf.WriteString("; ")
		buf.WriteString(o.NamedParams.String())
	}
	buf.WriteByte(')')
	buf.WriteString(FormatReturnVars(o.ReturnVars))
	return buf.String()
}

func (o *CompiledFunction) ToString() string {
	return ReprQuoteTyped("compiledFunction", o.HeaderString())
}

func (o *CompiledFunction) Format(f fmt.State, verb rune) {
	if verb == 'v' {
		f.Write([]byte(o.ToString()))
	}
}

// Copy implements the Copier interface.
func (o *CompiledFunction) Copy() Object {
	var insts []byte
	if o.Instructions != nil {
		insts = make([]byte, len(o.Instructions))
		copy(insts, o.Instructions)
	}

	var free []*ObjectPtr
	if o.Free != nil {
		// DO NOT Copy() elements; these are variable pointers
		free = make([]*ObjectPtr, len(o.Free))
		copy(free, o.Free)
	}

	var sourceMap map[int]int
	if o.SourceMap != nil {
		sourceMap = make(map[int]int, len(o.SourceMap))
		for k, v := range o.SourceMap {
			sourceMap[k] = v
		}
	}

	return &CompiledFunction{
		pool:         o.pool,
		NumLocals:    o.NumLocals,
		Instructions: insts,
		Free:         free,
		SourceMap:    sourceMap,
		Params:       o.Params,
		NamedParams:  o.NamedParams,
		ReturnVars:   o.ReturnVars,
		LocalNames:   o.LocalNames,
		Meta:         o.Meta,
		TypeParams:   o.TypeParams,
		TypeDeps:     o.TypeDeps,
	}
}

// IsFalsy implements Object interface.
func (*CompiledFunction) IsFalsy() bool { return false }

// Equal implements Object interface.
func (o *CompiledFunction) Equal(right Object) bool {
	v, ok := right.(*CompiledFunction)
	return ok && o == v
}

// SourcePos returns the source position of the instruction at ip.
func (o *CompiledFunction) SourcePos(ip int) source.Pos {
begin:
	if ip >= 0 {
		if p, ok := o.SourceMap[ip]; ok {
			return source.Pos(p)
		}
		ip--
		goto begin
	}
	return source.NoPos
}
func (o *CompiledFunction) WithNamedParams(names ...string) *CompiledFunction {
	params := make([]*NamedParam, len(names))

	for i, name := range names {
		p := &NamedParam{
			TypesSymbols: make(ParamType, 0),
		}

		if strings.HasPrefix(name, "**") {
			params[i].Var = true
			name = name[2:]
		}

		if pos := strings.IndexByte(name, '='); pos > 0 {
			p.Value = strings.TrimSpace(name[pos+1:])
			name = strings.TrimSpace(name[:pos])
		}

		if pos := strings.IndexByte(name, ' '); pos > 0 {
			t := name[pos+1:]
			name = name[:pos]
			if t[0] == '[' {
				t = strings.ReplaceAll(t[1:len(t)-1], " ", "")
			}
			tnames := strings.Split(t, ",")
			symbols := make(ParamType, len(tnames))
			for i2, tname := range tnames {
				tname = strings.TrimSpace(tname)
				symbols[i2] = &SymbolInfo{Name: tname}
			}
			p.TypesSymbols = symbols
		}

		name = strings.TrimSpace(name)
		p.Name = name
		p.Symbol = &SymbolInfo{Name: name}
		params[i] = p
	}

	o.NamedParams = *NewNamedParams(params...)
	return o
}

func (o *CompiledFunction) WithParams(names ...string) *CompiledFunction {
	params := make([]*Param, len(names))
	var (
		si    = -1
		newSi = func() int {
			si++
			return si
		}
	)

	for i, name := range names {
		p := &Param{
			Index:        i,
			Symbol:       &SymbolInfo{Index: newSi()},
			TypesSymbols: make(ParamType, 0),
		}

		if name[0] == '*' {
			p.Var = true
			name = name[1:]
		}

		if pos := strings.IndexByte(name, ' '); pos > 0 {
			t := name[pos+1:]
			p.Name = name[:pos]
			if t[0] == '[' {
				t = strings.ReplaceAll(t[1:len(t)-1], " ", "")
			}
			tnames := strings.Split(t, ",")
			symbols := make(ParamType, len(tnames))
			for i2, tname := range tnames {
				tname = strings.TrimSpace(tname)
				symbols[i2] = &SymbolInfo{Name: tname, Index: newSi()}
			}
			p.TypesSymbols = symbols
		} else {
			p.Name = name
		}

		p.Symbol.Name = name
		params[i] = p
	}

	o.Params = *NewParams(params...)
	return o
}

// Fprint writes constants and instructions to given Writer in a human readable form.
func (o *CompiledFunction) Fprint(builtins *Builtins, w io.Writer, bc *Bytecode) {
	o.FprintLP(builtins, bc.Constants, "", w)
}

// FprintLP writes constants and instructions to given Writer in a human readable form with line prefix.
func (o *CompiledFunction) FprintLP(builtins *Builtins, constants Array, linePrefix string, w io.Writer) {
	_, _ = fmt.Fprintf(w, "%s\n", o.ToString())
	_, _ = fmt.Fprintf(w, "%sLocals: %d\n", linePrefix, o.NumLocals)
	_, _ = fmt.Fprintf(w, "%sInstructions:\n", linePrefix)

	for _, line := range FormatInstructions(builtins, constants, o.Instructions, 0) {
		fmt.Fprintf(w, "%s\t%s\n", linePrefix, line)
	}

	if o.Free != nil {
		_, _ = fmt.Fprintf(w, "%sFree:%v\n", linePrefix, o.Free)
	}
	_, _ = fmt.Fprintf(w, "%sSourceMap:%v\n", linePrefix, o.SourceMap)
}

func (o *CompiledFunction) identical(other *CompiledFunction) bool {
	if o.FuncName != other.FuncName ||
		o.NumLocals != other.NumLocals ||
		o.Params.String() != other.Params.String() ||
		o.NamedParams.String() != other.NamedParams.String() ||
		o.ReturnVars.String() != other.ReturnVars.String() ||
		len(o.Instructions) != len(other.Instructions) ||
		len(o.Free) != len(other.Free) ||
		string(o.Instructions) != string(other.Instructions) {
		return false
	}
	for i := range o.Free {
		if o.Free[i].Equal(other.Free[i]) {
			return false
		}
	}
	return true
}

func (o *CompiledFunction) equalSourceMap(other *CompiledFunction) bool {
	if len(o.SourceMap) != len(other.SourceMap) {
		return false
	}
	for k, v := range o.SourceMap {
		vv, ok := other.SourceMap[k]
		if !ok || vv != v {
			return false
		}
	}
	return true
}

func (o *CompiledFunction) hash32() uint32 {
	hash := hashData32(2166136261, []byte{byte(o.NumLocals)})
	if !o.Params.Empty() {
		hash = hashData32(hash, []byte(o.Params.String()))
	}
	if o.NamedParams.len > 0 {
		hash = hashData32(hash, []byte(o.NamedParams.String()))
	}
	hash = hashData32(hash, o.Instructions)
	return hash
}

func (o *CompiledFunction) Call(c Call) (Object, error) {
	// Prefer the VM's standard call path: when the VM is running its loop this
	// runs o as a same-VM sub-run (no fork); otherwise it forks as before. Callers
	// with a VM should prefer vm.Call(o, ...) directly over o.Call(Call{VM: vm}).
	if c.VM != nil && c.VM.running {
		return c.VM.callCompiledInline(o, c.Args, &c.NamedArgs, !c.SkipValidation)
	}
	return NewInvoker(c.VM, o).ValidArgs(c.SkipValidation).Invoke(c.Args, &c.NamedArgs)
}

func (o *CompiledFunction) SetNamedParams(params ...*NamedParam) {
	o.NamedParams = *NewNamedParams(params...)
}

func (o *CompiledFunction) ValidateParamTypes(vm *VM, args Args) (err error) {
	// its params' types may be read of its constants: the gate first (of
	// the VM's pool: enterCompiled)
	if vm != nil && vm.bytecode != nil {
		if err = vm.enterCompiled(o); err != nil {
			return
		}
	}
	if o.Params.Var() {
		if required := o.Params.RequiredCount() - 1; args.Length() < required {
			return ErrWrongNumArguments.NewError(fmt.Sprintf("expected >= %d but got %d", required, args.Length()))
		}
	} else if args.Length() != o.Params.len {
		return ErrWrongNumArguments.NewError(fmt.Sprintf("expected %d but got %d", o.Params.len, args.Length()))
	}

	if o.Params.Typed() {
		var (
			l      = o.Params.len
			t      ParamType
			accept bool
			last   = o.Params.Items[l-1]
			// Resolve type symbols against this function's own closure (free vars),
			// not the caller's frame — argument validation runs before the callee
			// frame exists (see AcceptResolve / paramTypeSymbolValue).
			resolveSym = func(s *SymbolInfo) (Object, error) { return o.paramTypeSymbolValue(vm, s) }
		)
		if last.Var {
			l--
		}

		for i := 0; i < l; i++ {
			t = o.Params.Items[i].TypesSymbols
			if t == nil {
				continue
			}
			// The injected `this` receiver of a class/mixin method or property is
			// typed (its class, or a mixin's `@interface`) and verified by default —
			// the check is memoised on the root VM's interface-sat cache. Skip it when
			// RunFlagSkipReceiverTypeCheck is set (the receiver's shape is trusted).
			// A generic method (issue #23) is checked by value (it has type
			// parameters), but its receiver is given by the dispatch, its type
			// not captured (compileFunc): not checked either.
			if i == 0 && o.Params.Items[0].Name == "this" &&
				(o.receiverBound || len(o.TypeParams) > 0 || vm.runFlags.Has(RunFlagSkipReceiverTypeCheck)) {
				continue
			}
			arg := args.GetOnly(i)
			if accept, err = t.AcceptResolve(vm, arg, resolveSym); err != nil {
				return
			} else if !accept {
				// argType is only needed for the error message; resolve it here.
				return NewArgumentTypeError(strconv.Itoa(i+1)+"st ("+o.Params.Items[i].Name+")", t.stringResolve(resolveSym), vm.ResolveType(arg.Type()).Name())
			}
		}

		if last.Var {
			t = last.TypesSymbols
			args.WalkSkip(l, func(i int, arg Object) any {
				if accept, err = t.AcceptResolve(vm, arg, resolveSym); err == nil && !accept {
					err = NewArgumentTypeError(strconv.Itoa(i+1)+"st ("+o.Params.Items[i].Name+")", t.stringResolve(resolveSym), arg.Type().Name())
				}
				return err
			})
		}
	}
	return
}

// ReturnFragment is a value a template front-end returns from every function
// it makes — the markup built, whatever type the directive declares
// (gadx `@func total(items array) <int>`): its declared return type, which
// says what is written in it, is not checked against it.
type ReturnFragment interface {
	Object
	IsReturnFragment()
}

// ValidateReturn checks v, what o returns, against what o declares: the `::`
// cast built in its header, by the rules of the types of the params. One type
// (`<T>`, `<T?>`) is of v; several (`<tb? Table, p Point>`), of each item of v,
// an array of as many (`return a, b`). Nothing is checked when o declares none.
func (o *CompiledFunction) ValidateReturn(vm *VM, v Object) error {
	if !returnTypeChecked(o.ReturnVars) {
		return nil
	}
	if len(o.ReturnVars) == 1 {
		return o.validateReturnVar(vm, 0, v)
	}
	if _, ok := v.(ReturnFragment); ok {
		return nil
	}
	arr, ok := v.(Array)
	if !ok {
		return ErrIncompatibleAssign.NewErrorf("return of %s: %d values expected (%s), found %s",
			o.returnName(), len(o.ReturnVars), o.ReturnVars.String(), ReprQuote(vm.ResolveType(v.Type()).Name()))
	}
	if len(arr) != len(o.ReturnVars) {
		return ErrIncompatibleAssign.NewErrorf("return of %s: %d values expected (%s), found %d",
			o.returnName(), len(o.ReturnVars), o.ReturnVars.String(), len(arr))
	}
	for i, item := range arr {
		if err := o.validateReturnVar(vm, i, item); err != nil {
			return err
		}
	}
	return nil
}

func (o *CompiledFunction) returnName() string {
	if o.FuncName == "" || o.FuncName[0] == '#' { // anonymous: `#1`
		return "a function"
	}
	return o.FuncName
}

// validateReturnVar checks v against the i-th return type of o.
func (o *CompiledFunction) validateReturnVar(vm *VM, i int, v Object) error {
	var (
		rv      = o.ReturnVars[i]
		resolve = func(s *SymbolInfo) (Object, error) { return o.paramTypeSymbolValue(vm, s) }
	)
	if v == nil {
		v = Nil
	}
	if ok, err := rv.TypesSymbols.AcceptResolve(vm, v, resolve); err != nil || ok {
		return err
	}
	if _, ok := v.(ReturnFragment); ok {
		return nil
	}
	why := ""
	if t, _ := rv.TypesSymbols.cutNil(); len(t) == 1 {
		if to, err := resolve(t[0]); err != nil {
			return err
		} else if m, ok := to.(mismatchSayer); ok {
			if why = m.assignMismatch(vm, v); why != "" {
				why = ": " + why
			}
		}
	}
	at := ""
	if len(o.ReturnVars) > 1 {
		at = ordinal(i + 1)
	}
	if rv.Name != "" && rv.Name != "_" {
		at = strings.TrimSpace(at + " (" + rv.Name + ")")
	}
	if at != "" {
		at += ": "
	}
	return ErrIncompatibleAssign.NewErrorf("return of %s: %s%s is not assignable to %s%s",
		o.returnName(), at, ReprQuote(vm.ResolveType(v.Type()).Name()),
		ReprQuote(rv.TypesSymbols.stringResolve(resolve)), why)
}

// ordinal is n as a place: 1st, 2nd, 3rd, 4th, 11th.
func ordinal(n int) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return strconv.Itoa(n) + suffix
}

func (o *CompiledFunction) CanValidateParamTypes() bool {
	return o.Params.Typed()
}

// HasStructuralParamTypes reports whether any parameter is typed by a structural
// type literal (meti/interface), i.e. a type symbol resolved from a bytecode
// constant (ScopeConstant). Such params cannot be matched by identity in the
// dispatch tree, so a match against them must always be validated by value.
func (o *CompiledFunction) HasStructuralParamTypes() bool {
	// a type parameter's cell holds its constraint or its bound type — a
	// union, an interface —: always checked by value (issue #23)
	if len(o.TypeParams) > 0 {
		return true
	}
	switch atomic.LoadInt32(&o.structuralParams) {
	case 1:
		return false
	case 2:
		return true
	}
	res := int32(1)
	if o.computeStructuralParamTypes() {
		res = 2
	}
	atomic.StoreInt32(&o.structuralParams, res)
	return res == 2
}

func (o *CompiledFunction) computeStructuralParamTypes() bool {
	if !o.Params.Typed() {
		return false
	}
	for _, p := range o.Params.Items {
		for _, sym := range p.TypesSymbols {
			if sym != nil && sym.Scope == ScopeConstant {
				return true
			}
		}
	}
	return false
}

// callerHasStructuralParamTypes reports whether a caller has a structural
// parameter type that requires value-based validation on dispatch.
func callerHasStructuralParamTypes(co CallerObject) bool {
	if cf, ok := co.(*CompiledFunction); ok {
		return cf.HasStructuralParamTypes()
	}
	return false
}

func (o *CompiledFunction) ParamTypes(vm *VM) (types ParamsTypes, err error) {
	if o.Params.Typed() {
		types = make(ParamsTypes, o.Params.len)

		for i, p := range o.Params.Items {
			var ts ObjectTypes
			if len(p.TypesSymbols) > 0 {
				ts = make(ObjectTypes, len(p.TypesSymbols))
				for i2, symbol := range p.TypesSymbols {
					typ, err := o.paramTypeSymbolValue(vm, symbol)
					if err != nil {
						return nil, err
					}
					ot, ok := typ.(ObjectType)
					if mt, isMeta := typ.(MetaType); isMeta && mt.IsKind() {
						// a category (`type<class>`): no key of its own —
						// structural, checked by value (CanAssign)
						ok = false
					}
					if bt, isGeneric := typ.(*BuiltinObjType); isGeneric && bt.genericArity > 0 {
						// `x DictType`: a dict of any of its types, or one of
						// its types — checked by value (genericAccepts)
						ok = false
						atomic.StoreInt32(&o.structuralParams, 2)
					}
					if _, isContract := typ.(*Contract); isContract {
						// a contract: a field, a type, an instance fits it —
						// structural, checked by value, its overloads told
						// apart by the contract (TypedCallerMethod.Select)
						ok = false
						atomic.StoreInt32(&o.structuralParams, 2)
					}
					if !ok {
						// A structural type (meti/interface literal): permissive at
						// the ParamsTypes/dispatch level — the real check is
						// value-based in ValidateParamTypes (ParamType.Accept ->
						// TypeAssigner.CanAssign). An array type is an array: its
						// overloads (`[]int`, `[2]int`) are told apart by value
						// among the methods keyed by it (TypedCallerMethod.cands).
						ot = TAny
						if _, isArr := typ.(*ArrayType); isArr {
							ot = TArray
						}
					}
					ts[i2] = ot
				}
			} else {
				ts = ObjectTypes{TAny}
			}
			types[i] = ts
		}
	} else {
		types = make(ParamsTypes, o.Params.len)
		for i := range types {
			types[i] = ObjectTypes{TAny}
		}
	}

	if o.Params.variadic {
		types[len(types)-1] = VarParamTypes(types[len(types)-1].Items())
	}
	return
}

// paramTypeSymbolValue resolves the value of a parameter-type symbol. A free
// (closure) symbol is read from this function's own captured free variables, not
// from vm.curFrame: ParamTypes may be evaluated while another frame is current
// (e.g. the constructor recursion check in ClassInstance.Call), and the current
// frame's free variables are unrelated to this function's closure.
func (o *CompiledFunction) paramTypeSymbolValue(vm *VM, symbol *SymbolInfo) (Object, error) {
	var (
		v   Object
		err error
	)
	if symbol.Scope == ScopeFree && symbol.Index < len(o.Free) {
		v = *o.Free[symbol.Index].Value
	} else if v, err = vm.GetSymbolValue(symbol); err != nil {
		return nil, err
	}
	// A `type<X>` constant carries only X's symbol; resolve it to its dispatch /
	// validation form (MetaType{Target}) so both the ParamsTypes key and
	// CanAssign see the real target.
	if mt, ok := v.(MetaType); ok {
		// X of a `type<X>` read as the other type symbols: a free variable from
		// this function's closure
		return mt.resolveWith(func(s *SymbolInfo) (Object, error) {
			if s.Scope == ScopeFree && s.Index < len(o.Free) {
				return *o.Free[s.Index].Value, nil
			}
			return vm.GetSymbolValue(s)
		})
	}
	if symbol.Scope == ScopeConstant && len(o.Free) > 0 {
		return o.bindFreeTypeCells(vm, v), nil
	}
	return v, nil
}

// bindFreeTypeCells is the structural type v (`[]T`, `[n]int`, `*T`, a header) with
// the free variables of this function it names bound to their cells, as
// TypeCells binds them: the check runs before the frame of o exists. v
// itself when it names none.
func (o *CompiledFunction) bindFreeTypeCells(vm *VM, v Object) Object {
	w := typeCells{constants: vm.constants}
	switch v.(type) {
	case *ArrayType, *PtrType, *FuncHeaderObject, *MethodInterface:
		w.object(v)
	}
	if len(w.cells) == 0 {
		return v
	}
	b := &ifaceTypesBinder{vm: vm, done: map[*Interface]*Interface{}}
	for _, s := range w.cells {
		if s.Scope == ScopeFree && s.Index < len(o.Free) {
			if b.cells == nil {
				b.cells = make(map[int64]Object, len(w.cells))
			}
			b.cells[TypeKey(s)] = o.Free[s.Index]
		}
	}
	if b.cells != nil {
		if bound := b.constant(v); bound != nil {
			return bound
		}
	}
	return v
}

func (o *CompiledFunction) GetReturnVars() ReturnVars {
	return o.ReturnVars
}

func (o *CompiledFunction) Print(state *PrinterState) error {
	return state.WithoutRepr(func(s *PrinterState) error {
		return s.WriteString(ReprQuoteTyped("compiledFunction", o.HeaderString()))
	})
}

func hashData32(hash uint32, data []byte) uint32 {
	for _, c := range data {
		hash *= 16777619 // prime32
		hash ^= uint32(c)
	}
	return hash
}

// BindTypes is `fn[A, B]` (issue #23): a copy of fn whose type parameters hold
// the types given — types an array of them, or one —, in order; a nil (`_`)
// leaves its parameter as it is.
func (o *CompiledFunction) BindTypes(vm *VM, types Object) (Object, error) {
	args, ok := types.(Array)
	if !ok {
		args = Array{types}
	}
	if len(args) > len(o.TypeParams) {
		return nil, ErrType.NewErrorf("%s has %d type parameters, given %d type arguments", o.FuncName, len(o.TypeParams), len(args))
	}
	cp := *o
	cp.typesBound = true
	cp.Free = make([]*ObjectPtr, len(o.Free))
	copy(cp.Free, o.Free)
	for i, a := range args {
		if a == Nil || a == nil {
			continue // `_`: its constraint
		}
		if _, ok := a.(TypeAssigner); !ok && a != TAny {
			return nil, ErrType.NewErrorf("%s: type argument %s: %s is not a type", o.FuncName, o.TypeParams[i].Name, ReprQuote(a.ToString()))
		}
		if c := *o.Free[o.TypeParams[i].Free].Value; !typeSatisfies(a, c) {
			return nil, ErrType.NewErrorf("%s: type argument %s: %s does not satisfy %s", o.FuncName, o.TypeParams[i].Name, typeArgName(a), typeArgName(c))
		}
		v := a
		cp.Free[o.TypeParams[i].Free] = &ObjectPtr{Value: &v}
	}
	if len(o.TypeDeps) > 0 {
		targs := make(Array, len(o.TypeParams))
		for i, tp := range o.TypeParams {
			targs[i] = *cp.Free[tp.Free].Value
		}
		for _, d := range o.TypeDeps {
			v, err := vm.Call(*cp.Free[d.Thunk].Value, Args{targs}, nil)
			if err != nil {
				return nil, err
			}
			cp.Free[d.Free] = &ObjectPtr{Value: &v}
		}
	}
	return &cp, nil
}

// Pool is the pool of the constants o's instructions read (Bytecode.Pool); 0,
// not known.
func (o *CompiledFunction) Pool() uint64 { return o.pool }

// SetPool makes p the pool of bc and of its functions (its main, its
// constants', its modules' inits): a program decoded, or made by a host, its
// own pool (NewConstantsPool) — a function of it run only by a program of it.
func (bc *Bytecode) SetPool(p uint64) {
	bc.Pool = p
	if bc.Main != nil {
		bc.Main.pool = p
	}
	for _, k := range bc.Constants {
		if f, ok := k.(*CompiledFunction); ok {
			f.pool = p
		}
	}
	for _, m := range bc.Modules {
		if m != nil && m.InitCompiledFunc != nil {
			m.InitCompiledFunc.pool = p
		}
	}
}
