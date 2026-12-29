package gad

// The element types of a structural type written as a value — `[]Size`,
// `*Item` — are symbols, resolved when a value is checked against it. A local
// or free variable of the function that writes it reads from that function's
// frame, gone once it returns:
//
//	mk := func() {
//		enum Size { S, M }
//		class Form { sizes []Size } // the type []Size: Size, a local of mk
//		return Form
//	}
//
// As an interface's field types are (objects_interface_types.go), they are
// bound where the type is written: TypeCells(type, keys, cell…), a copy whose
// elements read the cells — as a closure captures them.

// TypeCells is the `TypeCells(type, keys, cell…)` builtin a structural type
// (an *ArrayType, a *PtrType) compiles to when its element types name a local
// or free variable: a copy with them bound to the cells — cells[i] by the
// TypeKey keys[i].
func TypeCellsFunc(c Call) (Object, error) {
	if err := c.Args.CheckMinLen(2); err != nil {
		return nil, err
	}
	keys, ok := c.Args.Get(1).(Array)
	if !ok {
		return nil, NewArgumentTypeError("2nd (keys)", "array", c.Args.Get(1).Type().Name())
	}
	if n := c.Args.Length() - 2; n != len(keys) {
		return nil, ErrWrongNumArguments.NewErrorf("want %d cells, got %d", len(keys), n)
	}
	cells := make(map[int64]Object, len(keys))
	for i, k := range keys {
		key, ok := k.(Int)
		if !ok {
			return nil, NewArgumentTypeError("2nd (keys)", "array of int", k.Type().Name())
		}
		cells[int64(key)] = c.Args.Get(i + 2)
	}
	b := &ifaceTypesBinder{vm: c.VM, cells: cells, done: map[*Interface]*Interface{}}
	if t := b.constant(c.Args.Get(0)); t != nil {
		return t, nil
	}
	return c.Args.Get(0), nil
}

// elemResolver resolves the symbols of elem: what bound has of them (a cell
// read now), else the symbol in the current frame.
func elemResolver(vm *VM, elem ParamType, bound []Object) func(*SymbolInfo) (Object, error) {
	return func(s *SymbolInfo) (Object, error) {
		for i, e := range elem {
			if e != s || i >= len(bound) || bound[i] == nil {
				continue
			}
			if p, ok := bound[i].(*ObjectPtr); ok {
				// a cell taken before its variable was defined is left
				// behind by the definition: the frame's, while it runs
				if *p.Value != nil {
					return *p.Value, nil
				}
				break
			}
			return bound[i], nil
		}
		return vm.GetSymbolValue(s)
	}
}

// typeCells are the local and free variables a type names: their keys (TypeKey)
// and their symbols, found by walking the constants its types write.
type typeCells struct {
	constants []Object
	// skip is the name of a type that is not one of them: the interface being
	// declared; named, that it is named
	skip   string
	named  bool
	cells  []*SymbolInfo
	seen   map[int64]bool
	walked map[Object]bool
}

func newTypeCells(constants []Object, skip string) *typeCells {
	return &typeCells{constants: constants, skip: skip}
}

// keys are the keys of the cells; nil when there are none.
func (w *typeCells) keys() (keys Array) {
	for _, s := range w.cells {
		keys = append(keys, Int(TypeKey(s)))
	}
	return
}

func (w *typeCells) symbols(syms ParamType) {
	for _, s := range syms {
		switch s.Scope {
		case ScopeLocal, ScopeFree, ScopeGlobal:
			if w.skip != "" && s.Name == w.skip {
				w.named = true
			} else if s.Scope != ScopeGlobal && !w.seen[TypeKey(s)] {
				if w.seen == nil {
					w.seen = map[int64]bool{}
				}
				w.seen[TypeKey(s)] = true
				w.cells = append(w.cells, s)
			}
		case ScopeConstant:
			w.object(w.constants[s.Index])
		}
	}
}

func (w *typeCells) header(h *FuncHeaderObject) {
	if h == nil {
		return
	}
	for _, list := range []Array{h.Params, h.NamedParams, h.Return} {
		for _, o := range list {
			if ti, _ := o.(*TypedIdent); ti != nil {
				w.symbols(ti.TypesSymbols)
			}
		}
	}
}

// object walks a structural type constant.
func (w *typeCells) object(o Object) {
	switch t := o.(type) {
	case *ArrayType:
		// the element types, and the variables the sizes name
		w.symbols(t.Elem)
		w.symbols(t.SizeSyms)
	case *PtrType:
		w.symbols(t.Elem)
	case *FuncHeaderObject:
		w.header(t)
	case *MethodInterface:
		for _, h := range t.Headers {
			w.header(h)
		}
	case *Interface:
		if w.walked[t] {
			return
		}
		if w.walked == nil {
			w.walked = map[Object]bool{}
		}
		w.walked[t] = true
		for _, f := range t.Fields {
			w.symbols(f.TypesSymbols)
		}
		if t.Elem != nil {
			w.symbols(t.Elem.TypesSymbols)
		}
		for _, m := range t.Methods {
			for _, h := range m.Headers {
				w.header(h)
			}
		}
		for _, cf := range t.ContextFuncs {
			for _, h := range cf.Headers {
				w.header(h)
			}
		}
	}
}
