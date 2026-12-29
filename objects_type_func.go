package gad

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/gad-lang/gad/utils"
)

// A function header is a type: `<(x int) <ret any>>`, written where a type goes
// or named (`Rows := <(offset int, limit int) <array>>`, `fn :: Rows`). It
// accepts a CALLABLE one of whose signatures matches it: as many parameters,
// each taking what the header gives it, and a return the header takes. What a
// type cannot tell before the call — a parameter or a return with no declared
// type, `any`, a structural type against another — is accepted: the function
// checks its arguments and its return when it is called.
//
// A header is the one single type that must be enveloped as a slice element
// (`[]<(x int)>`), because its own syntax already is the `<…>` envelope.

var (
	_ Object        = (*FuncHeaderObject)(nil)
	_ TypeAssigner  = (*FuncHeaderObject)(nil)
	_ vmCanAssigner = (*FuncHeaderObject)(nil)
	_ mismatchSayer = (*FuncHeaderObject)(nil)
)

// NewFuncType is the type of a function named name, of the params, the named
// params and the return of h — what a host gives its scripts, or checks what
// they give it by (AssignToType):
//
//	rows := gad.NewFuncType("RowsFunc", gad.NewFunctionHeader().
//		WithParams(func(p func(string) *gad.ParamBuilder) {
//			p("offset").Type(gad.TInt)
//			p("limit").Type(gad.TInt)
//		}).
//		WithReturnVars(func(ret func(string, ...gad.TypeAssigner)) { ret("", gad.TArray) }))
func NewFuncType(name string, h *FunctionHeader) *FuncHeaderObject {
	t := &FuncHeaderObject{FuncName: name}
	types := func(ts ObjectTypes) (arr Array) {
		for _, ot := range ts {
			arr = append(arr, ot)
		}
		return
	}
	for _, p := range h.Params.Items {
		t.Params = append(t.Params, &TypedIdent{Name: p.Name, Types: types(p.Types)})
	}
	for _, p := range h.NamedParams.Items {
		t.NamedParams = append(t.NamedParams, &TypedIdent{Name: p.Name, Types: types(p.Types)})
	}
	for _, r := range h.ReturnVars {
		ti := &TypedIdent{Name: r.Name, Types: types(r.Types)}
		for _, a := range r.Assigners {
			ti.Types = append(ti.Types, a)
		}
		t.Return = append(t.Return, ti)
	}
	return t
}

// typeName is the header as a type is named in a message: its name, or, with
// none of its own, what it is: `<(offset int, limit int) <array>>`.
func (h *FuncHeaderObject) typeName() string {
	if h.FuncName != "" && !strings.Contains(h.FuncName, "#") {
		return h.FuncName
	}
	cp := *h
	cp.FuncName, cp.Module = "", nil
	return cp.String()
}

// AssignTo is how a structural type is asked "does this value satisfy you": the
// caller passes the receiver itself as `to` (see ifaceFieldTypeOK).
func (h *FuncHeaderObject) AssignTo(vm *VM, obj Object, to TypeAssigner) (Object, error) {
	if to != TypeAssigner(h) || h.assignMismatch(vm, obj) != "" {
		return nil, ErrIncompatibleAssign
	}
	return obj, nil
}

// CanAssign is CanAssignVM without a VM: the types only a VM resolves are not
// compared.
func (h *FuncHeaderObject) CanAssign(obj Object) (bool, error) { return h.CanAssignVM(nil, obj) }

// CanAssignVM reports whether obj is a callable with a signature the header
// matches.
func (h *FuncHeaderObject) CanAssignVM(vm *VM, obj Object) (bool, error) {
	return h.assignMismatch(vm, obj) == "", nil
}

// assignMismatch says why obj is refused (mismatchSayer), "" when it is not.
func (h *FuncHeaderObject) assignMismatch(vm *VM, obj Object) string {
	if !Callable(obj) {
		return "it is not a function"
	}
	return headerMismatch(vm, h, funcSigsOf(vm, obj))
}

// funcSig is a signature of a callable, as the types it declares: a slot nil
// has none. fallback is a callable that declares nothing: it matches any
// header.
type funcSig struct {
	params   []Array
	ret      []Array
	fallback bool
}

// funcSigsOf are the signatures of obj, one by method; nil when it is no
// function whose signature can be read.
func funcSigsOf(vm *VM, obj Object) (sigs []*funcSig) {
	err := SplitCaller(vm, obj,
		func(co CallerObject, types ParamsTypes) error {
			if types == nil {
				sigs = append(sigs, &funcSig{fallback: true})
				return nil
			}
			sig := &funcSig{params: make([]Array, len(types))}
			for i, t := range types {
				for _, ot := range t.Items() {
					sig.params[i] = append(sig.params[i], ot)
				}
			}
			declaredTypes(sig, vm, co)
			sigs = append(sigs, sig)
			return nil
		},
		func(CallerObject) error { sigs = append(sigs, &funcSig{fallback: true}); return nil },
	)
	if err != nil {
		return nil
	}
	return
}

// declaredTypes is (*funcSig).declared, set in init: it resolves types, which
// reach BuiltinObjects, whose `implements` reads signatures.
var declaredTypes func(s *funcSig, vm *VM, co CallerObject)

func init() { declaredTypes = (*funcSig).declared }

// declared sets the types co declares, whole: the types of the dispatch
// (ParamsTypes) have a structural type as any, and a method of a union by each
// of its types.
func (s *funcSig) declared(vm *VM, co CallerObject) {
	for {
		m, ok := co.(interface{ Caller() CallerObject })
		if !ok || m.Caller() == nil {
			break
		}
		co = m.Caller()
	}
	switch f := co.(type) {
	case *CompiledFunction:
		resolve := func(syms ParamType) (types Array) {
			for _, sym := range syms {
				v, err := f.paramTypeSymbolValue(vm, sym)
				if err != nil || v == nil {
					return nil // not to be told here: the call checks it
				}
				types = append(types, v)
			}
			return
		}
		if vm != nil && len(f.Params.Items) == len(s.params) {
			for i, p := range f.Params.Items {
				s.params[i] = resolve(p.TypesSymbols)
			}
		}
		for _, r := range f.ReturnVars {
			var types Array
			if vm != nil {
				types = resolve(r.TypesSymbols)
			}
			s.ret = append(s.ret, types)
		}
	case TypedCallerObjectWithParamTypes:
		for _, r := range f.ReturnVars() {
			var types Array
			for _, a := range r.Assigners {
				types = append(types, a)
			}
			for _, t := range r.Types {
				types = append(types, t)
			}
			s.ret = append(s.ret, types)
		}
	}
}

// headerMatchesAny reports whether one of sigs matches h.
func headerMatchesAny(vm *VM, h *FuncHeaderObject, sigs []*funcSig) bool {
	return headerMismatch(vm, h, sigs) == ""
}

// headerMismatch says why none of sigs matches h, "" when one does.
func headerMismatch(vm *VM, h *FuncHeaderObject, sigs []*funcSig) (why string) {
	for _, sig := range sigs {
		if why = sig.mismatch(vm, h); why == "" {
			return ""
		}
	}
	switch len(sigs) {
	case 0:
		return "it has no signature"
	case 1:
		return why
	}
	return fmt.Sprintf("none of its %d methods is of %s", len(sigs), h.typeName())
}

// mismatch says why s does not match h, "" when it does.
func (s *funcSig) mismatch(vm *VM, h *FuncHeaderObject) string {
	if s.fallback {
		return ""
	}
	if len(s.params) != len(h.Params) {
		return fmt.Sprintf("it takes %s, not %d", countOf(len(s.params), "parameter"), len(h.Params))
	}
	for i, p := range h.Params {
		ti, _ := p.(*TypedIdent)
		if ti == nil {
			return "the header has a parameter that is not one"
		}
		if ti.Self {
			// `@self`, the interface: taken by a slot that declares no type
			if !takesAny(s.params[i]) {
				return fmt.Sprintf("its %s parameter does not take the interface itself", ordinal(i+1))
			}
			continue
		}
		given, err := ti.resolveTypes(vm)
		if err != nil || typesFit(vm, given, s.params[i]) {
			continue
		}
		name := ""
		if ti.Name != "" && ti.Name != "_" {
			name = " (" + ti.Name + ")"
		}
		return fmt.Sprintf("its %s parameter%s takes %s, not %s",
			ordinal(i+1), name, typesText(s.params[i]), typesText(given))
	}
	if len(s.ret) == 0 || len(h.Return) == 0 {
		return ""
	}
	if len(s.ret) != len(h.Return) {
		// several values are an array of them, so one declared an array fits
		switch {
		case len(h.Return) == 1:
			ti, _ := h.Return[0].(*TypedIdent)
			if ti == nil {
				return ""
			}
			want, err := ti.resolveTypes(vm)
			if err != nil || typesFit(vm, Array{TArray}, want) {
				return ""
			}
			return fmt.Sprintf("it returns %s, not %s", countOf(len(s.ret), "value"), typesText(want))
		case len(s.ret) == 1 && typesFit(vm, s.ret[0], Array{TArray}):
			return ""
		}
		return fmt.Sprintf("it returns %s, not %d", countOf(len(s.ret), "value"), len(h.Return))
	}
	for i, r := range h.Return {
		ti, _ := r.(*TypedIdent)
		if ti == nil {
			continue
		}
		want, err := ti.resolveTypes(vm)
		if err != nil || typesFit(vm, s.ret[i], want) {
			continue
		}
		at := ""
		if len(h.Return) > 1 {
			at = " " + ordinal(i+1)
		}
		return fmt.Sprintf("it returns %s%s, not %s", typesText(s.ret[i]), at, typesText(want))
	}
	return ""
}

func countOf(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return strconv.Itoa(n) + " " + what
}

func typesText(types Array) string {
	if len(types) == 0 {
		return ReprQuote(TAny.Name())
	}
	names := make([]string, len(types))
	for i, t := range types {
		if ta, ok := t.(TypeAssigner); ok {
			names[i] = TypeAssignerName(ta)
		} else {
			names[i] = t.ToString()
		}
	}
	return ReprQuote(strings.Join(names, "|"))
}

func takesAny(types Array) bool {
	for _, t := range types {
		if t == nil || t == Object(TAny) {
			return true
		}
	}
	return len(types) == 0
}

// typesFit reports whether a value of any of the types from may be given where
// one of the types to is taken. None, or any, on a side is a type not told: it
// fits.
func typesFit(vm *VM, from, to Array) bool {
	from, to = unionMembers(from), unionMembers(to)
	if takesAny(from) || takesAny(to) {
		return true
	}
next:
	for _, f := range from {
		for _, t := range to {
			if typeFits(vm, f, t) {
				continue next
			}
		}
		return false
	}
	return true
}

// unionMembers are types with the unions among them opened.
func unionMembers(types Array) Array {
	var out Array
	for i, t := range types {
		if u, ok := t.(*TypeUnion); ok {
			if out == nil {
				out = append(make(Array, 0, len(types)+len(u.Types)), types[:i]...)
			}
			out = append(out, unionMembers(Array(u.Types))...)
		} else if out != nil {
			out = append(out, t)
		}
	}
	if out == nil {
		return types
	}
	return out
}

// typeFits reports whether a value of the type from may be one of the type to:
// false only when no value of from is one.
func typeFits(vm *VM, from, to Object) bool {
	if sameType(from, to) {
		return true
	}
	if nominal(from) == nil {
		// a structural type: an array type's values are arrays, the others'
		// are not told
		if _, ok := from.(*ArrayType); ok && nominal(to) != nil {
			return typeFits(vm, TArray, to)
		}
		return true
	}
	f := nominal(from)
	if t := nominal(to); t != nil {
		if cls, ok := f.(*Class); ok {
			// a class is one of its parents
			of := false
			cls.Walk(func(parent *Class) utils.WalkMode {
				if of = Object(parent) == Object(t); of {
					return utils.WalkModeBreak
				}
				return utils.WalkModeContinue
			})
			if of {
				return true
			}
		}
		return IsAssignableTo(f, t) || IsTypeAssignableTo(f, t)
	}
	// a structural type and a type whose every value has the same members: the
	// zero value of it answers for all
	if key, ok := builtinTypeKey(f); ok {
		var zero Object
		switch key {
		case TNil:
			zero = Nil
		case TStr:
			zero = Str("")
		case TRawStr:
			zero = RawStr("")
		case TInt:
			zero = Int(0)
		case TUint:
			zero = Uint(0)
		case TFloat:
			zero = Float(0)
		case TBool:
			zero = False
		case TArray:
			if _, ok := to.(*Interface); ok {
				zero = Array{}
			}
		}
		if _, isContract := to.(*Contract); zero != nil && vm != nil && !isContract {
			_, err := AssignToType(vm, zero, to)
			return err == nil
		}
	}
	return true
}

// builtinTypeKey is the key of the builtin type t (a VM has its own copies).
func builtinTypeKey(t ObjectType) (BuiltinObjTypeKey, bool) {
	switch t := t.(type) {
	case *BuiltinObjType:
		return t.TypeKey(), true
	case BuiltinObjTypeKey:
		return t, true
	}
	return 0, false
}

// nominal is t when its values are told by their type; nil when they are by
// what they are — a structural type, a contract, a category of types, a
// generic type with no arguments.
func nominal(t Object) ObjectType {
	switch t := t.(type) {
	case *Contract, MetaType:
		return nil
	case *BuiltinObjType:
		if t.genericArity > 0 {
			return nil
		}
		return t
	case ObjectType:
		return t
	}
	return nil
}
