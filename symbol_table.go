// Copyright (c) 2020-2023 Ozan Hacıbekiroğlu.
// Use of this source code is governed by a MIT License
// that can be found in the LICENSE file.

package gad

import (
	"errors"
	"fmt"
	"sort"
	"strconv"

	"github.com/gad-lang/gad/parser/node"
)

// SymbolScope represents a symbol scope.
type SymbolScope uint8

// List of symbol scopes
const (
	ScopeGlobal SymbolScope = iota + 1
	ScopeLocal
	ScopeBuiltin
	ScopeFree
	ScopeModule
	// ScopeConstant references a bytecode constant by Index. Used for a
	// structural type reference (a `meti`/`interface` literal compiled to a
	// constant and used as a parameter/field type).
	ScopeConstant
)

func (s SymbolScope) String() string {
	switch s {
	case 0:
		return ""
	case ScopeGlobal:
		return "GLOBAL"
	case ScopeLocal:
		return "LOCAL"
	case ScopeBuiltin:
		return "BUILTIN"
	case ScopeFree:
		return "FREE"
	case ScopeModule:
		return "MODULE"
	case ScopeConstant:
		return "CONSTANT"
	default:
		return "SCOPE:" + strconv.FormatUint(uint64(s), 10)
	}
}

type SymbolInfo struct {
	Name  string
	Index int
	Scope SymbolScope
}

var _ Object = (*SymbolInfo)(nil)

func (s *SymbolInfo) IsFalsy() bool {
	return false
}

func (s *SymbolInfo) Type() ObjectType {
	return TSymbol
}

func (s *SymbolInfo) ToString() string {
	return fmt.Sprint(s)
}

func (s *SymbolInfo) Equal(right Object) bool {
	if s2, ok := right.(*SymbolInfo); ok {
		return fmt.Sprint(s) == fmt.Sprint(s2)
	}
	return false
}

// Symbol represents a symbol in the symbol table.
type Symbol struct {
	SymbolInfo
	Assigned bool
	Constant bool
	Original *Symbol
	// Typed is the type of a var or a const declared with one (`var x T`):
	// what it is given is made of its type (:typedValue); nil, untyped.
	Typed *node.TypedIdentExpr
	// hoistPending marks a const the block declared at its start whose
	// declaration has not assigned it yet (compiler_hoist.go).
	hoistPending bool
}

// TypedOf is the type the symbol was declared with — a free one's, its
// original's —; nil when it has none.
func (s *Symbol) TypedOf() *node.TypedIdentExpr {
	for x := s; x != nil; x = x.Original {
		if x.Typed != nil {
			return x.Typed
		}
	}
	return nil
}

func (s *Symbol) String() string {
	var original string
	if s.Original != nil {
		original = "Original:%s " + s.Original.ToString()
	}
	return fmt.Sprintf("Symbol{Literal:%s Index:%d Scope:%s Assigned:%v "+
		"%sConstant:%t}",
		s.Name, s.Index, s.Scope, s.Assigned, original, s.Constant)
}

// SymbolTable represents a symbol table.
type SymbolTable struct {
	parent           *SymbolTable
	maxDefinition    int
	numDefinition    int
	params           Params
	namedParams      NamedParams
	paramsDefined    bool
	store            map[string]*Symbol
	disabledBuiltins map[string]struct{}
	frees            []*Symbol
	block            bool
	// example marks the scope an `example` opened (issue #22): of the module
	// still, for a `global` declared in it
	example          bool
	disableParams    bool
	shadowedBuiltins []string
	builtins         BuiltinsNameSet
	// localNames records slot index -> name for every local defined in this
	// function scope (including nested blocks), used for debug symbols. Only the
	// function-root table (block == false) accumulates it.
	localNames map[int]string
}

// fnRoot returns the enclosing function (or global) scope, i.e. the first
// non-block table walking up the parent chain.
func (st *SymbolTable) fnRoot() *SymbolTable {
	for st.block && st.parent != nil {
		st = st.parent
	}
	return st
}

// LocalNames returns the recorded slot index -> name map for this function
// scope (debug symbols). The returned map must not be mutated.
func (st *SymbolTable) LocalNames() map[int]string { return st.fnRoot().localNames }

// NewSymbolTable creates new symbol table object.
func NewSymbolTable(builtins BuiltinsNameSet) *SymbolTable {
	return &SymbolTable{
		store:    make(map[string]*Symbol),
		builtins: builtins,
	}
}

// Fork creates a new symbol table for a new scope.
func (st *SymbolTable) Fork(block bool) *SymbolTable {
	fork := NewSymbolTable(st.builtins)
	fork.parent = st
	fork.block = block
	fork.disableParams = st.disableParams
	return fork
}

// Parent returns the outer scope of the current symbol table.
func (st *SymbolTable) Parent(skipBlock bool) *SymbolTable {
	if skipBlock && st.block {
		return st.parent.Parent(skipBlock)
	}
	return st.parent
}

func (st *SymbolTable) Builtins() BuiltinsNameSet {
	return st.builtins
}

// EnableParams enables or disables definition of parameters.
func (st *SymbolTable) EnableParams(v bool) *SymbolTable {
	st.disableParams = !v
	return st
}

// InBlock returns true if symbol table belongs to a block.
func (st *SymbolTable) InBlock() bool {
	return st.block
}

// DefineParams sets parameters defined in the scope with then variables. This can be called only once.
func (st *SymbolTable) DefineParams(positional *Params, named *NamedParams) (err error) {
	if positional == nil {
		positional = NewParams()
	}

	if named == nil {
		named = NewNamedParams()
	}

	if err = st.defineParams(positional, named); err != nil {
		return
	}

	var symbols []*Symbol

	if symbols, err = st.defineParamsVar(append(positional.Names(), named.Names()...)); err != nil {
		return
	}

	var i int

	for _, item := range positional.Items {
		item.Symbol = &symbols[i].SymbolInfo
		if item.TypesSymbols == nil {
			item.TypesSymbols = make(ParamType, 0)
		}
		i++
	}

	for _, item := range named.Items {
		item.Symbol = &symbols[i].SymbolInfo
		if item.TypesSymbols == nil {
			item.TypesSymbols = make(ParamType, 0)
		}
		i++
	}

	return
}

// defineParams sets parameters defined in the scope. This can be called only once.
func (st *SymbolTable) defineParams(positional *Params, named *NamedParams) (err error) {
	if st.paramsDefined {
		return errors.New("parameters already defined")
	}

	st.paramsDefined = true
	st.params = *positional
	st.namedParams = *named

	return
}

// SetNamedParams sets parameters defined in the scope. This can be called only once.
func (st *SymbolTable) SetNamedParams(params ...*NamedParam) (err error) {
	if len(params) == 0 {
		return nil
	}

	if st.namedParams.len > 0 {
		return errors.New("named parameters already defined")
	}

	namedParams := NewNamedParams(params...)
	st.namedParams = *namedParams

	return
}

func (st *SymbolTable) defineParamsVar(names []string) (symbols []*Symbol, err error) {
	if st.disableParams {
		return nil, errors.New("parameters disabled")
	}

	symbols = make([]*Symbol, len(names))

	for i, name := range names {
		if _, ok := st.store[name]; ok && name != "_" {
			return nil, fmt.Errorf("%q redeclared in this block", name)
		}
		symbol := &Symbol{SymbolInfo: SymbolInfo{
			Name:  name,
			Index: st.NextIndex(),
			Scope: ScopeLocal,
		}}
		st.numDefinition++
		st.store[name] = symbol
		st.updateMaxDefs(symbol.Index + 1)
		st.shadowBuiltin(name)
		symbols[i] = symbol
	}
	return
}

func (st *SymbolTable) find(name string, scopes ...SymbolScope) (*Symbol, bool) {
	if symbol, ok := st.store[name]; ok {
		if len(scopes) == 0 {
			return symbol, ok
		}

		for _, s := range scopes {
			if s == symbol.Scope {
				return symbol, true
			}
		}
	}
	return nil, false
}

// lookup is the symbol name is bound to in st or an enclosing table, as it
// was defined there — Resolve without its side effects (no free symbol
// defined, no builtin stored); nil when none.
func (st *SymbolTable) lookup(name string) *Symbol {
	for t := st; t != nil; t = t.parent {
		if symbol, ok := t.store[name]; ok {
			return symbol
		}
	}
	return nil
}

// Resolve resolves a symbol with a given name.
func (st *SymbolTable) Resolve(name string) (symbol *Symbol, ok bool) {
	symbol, ok = st.store[name]
	if !ok && st.parent != nil {
		symbol, ok = st.parent.Resolve(name)
		if !ok {
			return
		}

		if !st.block &&
			symbol.Scope != ScopeGlobal &&
			symbol.Scope != ScopeBuiltin {
			return st.defineFree(symbol), true
		}
	}

	if !ok && st.parent == nil && !st.isBuiltinDisabled(name) {
		if idx := st.builtins[name]; idx > 0 {
			symbol = &Symbol{SymbolInfo: SymbolInfo{
				Name:  name,
				Index: int(idx),
				Scope: ScopeBuiltin,
			}}
			st.store[name] = symbol
			return symbol, true
		}
	}
	return
}

// DefineLocal adds a new symbol with ScopeLocal in the current scope.
func (st *SymbolTable) DefineLocal(name string) (*Symbol, bool) {
	symbol, ok := st.store[name]
	if ok {
		return symbol, true
	}

	index := st.NextIndex()

	symbol = &Symbol{SymbolInfo: SymbolInfo{
		Name:  name,
		Index: index,
		Scope: ScopeLocal,
	}}

	st.numDefinition++
	st.store[name] = symbol

	st.updateMaxDefs(symbol.Index + 1)
	st.shadowBuiltin(name)

	// Record the slot name on the function-root table for debug symbols.
	root := st.fnRoot()
	if root.localNames == nil {
		root.localNames = map[int]string{}
	}
	root.localNames[symbol.Index] = name

	return symbol, false
}

func (st *SymbolTable) defineFree(original *Symbol) *Symbol {
	// no duplicate symbol exists in "frees" because it is stored in map
	// and next Resolve call returns existing symbol
	st.frees = append(st.frees, original)
	symbol := &Symbol{
		SymbolInfo: SymbolInfo{
			Name:  original.Name,
			Index: len(st.frees) - 1,
			Scope: ScopeFree,
		},
		Constant: original.Constant,
		Original: original,
	}

	st.store[original.Name] = symbol
	st.shadowBuiltin(original.Name)
	return symbol
}

func (st *SymbolTable) updateMaxDefs(numDefs int) {
	if numDefs > st.maxDefinition {
		st.maxDefinition = numDefs
	}

	if st.block {
		st.parent.updateMaxDefs(numDefs)
	}
}

// NextIndex returns the next symbol index.
func (st *SymbolTable) NextIndex() int {
	if st.block {
		return st.parent.NextIndex() + st.numDefinition
	}
	return st.numDefinition
}

// DefineGlobal adds a new symbol with ScopeGlobal in the current scope.
func (st *SymbolTable) DefineGlobal(name string) (*Symbol, error) {
	// in the scopes examples opened: the module's (issue #22)
	for st.example && st.parent != nil {
		st = st.parent
	}
	if st.parent != nil {
		return nil, errors.New("global declaration can be at top scope")
	}

	sym, ok := st.store[name]
	if ok {
		if sym.Scope != ScopeGlobal {
			return nil, fmt.Errorf("%q redeclared in this block", name)
		}
		return sym, nil
	}

	s := &Symbol{SymbolInfo: SymbolInfo{
		Name:  name,
		Index: -1,
		Scope: ScopeGlobal,
	}}

	st.store[name] = s
	st.shadowBuiltin(name)
	return s, nil
}

// DefineGlobals adds a new symbols with ScopeGlobal in the current scope.
func (st *SymbolTable) DefineGlobals(names []string) (s []*Symbol, err error) {
	s = make([]*Symbol, len(names))
	for i, name := range names {
		var symbol *Symbol
		if symbol, err = st.DefineGlobal(name); err != nil {
			return
		}
		s[i] = symbol
	}
	return
}

// MaxSymbols returns the total number of symbols defined in the scope.
func (st *SymbolTable) MaxSymbols() int {
	return st.maxDefinition
}

// Params returns parameters for the scope.
func (st *SymbolTable) Params() Params {
	return st.params
}

// NamedParams returns named parameters for the scope.
func (st *SymbolTable) NamedParams() NamedParams {
	return st.namedParams
}

// FreeSymbols returns registered free symbols for the scope.
func (st *SymbolTable) FreeSymbols() []*Symbol {
	return st.frees
}

// Symbols returns registered symbols for the scope.
func (st *SymbolTable) Symbols() []*Symbol {
	out := make([]*Symbol, 0, len(st.store))
	for _, s := range st.store {
		out = append(out, s)
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].Index < out[j].Index
	})

	return out
}

// DisableBuiltin disables given builtin name(s).
// Compiler returns `Compile Error: unresolved reference "builtin name"`
// if a disabled builtin is used.
func (st *SymbolTable) DisableBuiltin(names ...string) *SymbolTable {
	if len(names) == 0 {
		return st
	}

	if st.parent != nil {
		return st.parent.DisableBuiltin(names...)
	}

	if st.disabledBuiltins == nil {
		st.disabledBuiltins = make(map[string]struct{})
	}

	for _, n := range names {
		st.disabledBuiltins[n] = struct{}{}
	}
	return st
}

// DisabledBuiltins returns disabled builtin names.
func (st *SymbolTable) DisabledBuiltins() []string {
	if st.parent != nil {
		return st.parent.DisabledBuiltins()
	}

	if st.disabledBuiltins == nil {
		return nil
	}

	names := make([]string, 0, len(st.disabledBuiltins))
	for n := range st.disabledBuiltins {
		names = append(names, n)
	}
	return names
}

// isBuiltinDisabled returns true if builtin name marked as disabled.
func (st *SymbolTable) isBuiltinDisabled(name string) bool {
	if st.parent != nil {
		return st.parent.isBuiltinDisabled(name)
	}

	_, ok := st.disabledBuiltins[name]
	return ok
}

// ShadowedBuiltins returns all shadowed builtin names including parent symbol
// tables'. Returing slice may contain duplicate names.
func (st *SymbolTable) ShadowedBuiltins() []string {
	var out []string
	if len(st.shadowedBuiltins) > 0 {
		out = append(out, st.shadowedBuiltins...)
	}

	if st.parent != nil {
		out = append(out, st.parent.ShadowedBuiltins()...)
	}
	return out
}

func (st *SymbolTable) shadowBuiltin(name string) {
	if _, ok := BuiltinsMap[name]; ok {
		st.shadowedBuiltins = append(st.shadowedBuiltins, name)
	}
}
