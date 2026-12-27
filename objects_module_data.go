package gad

// StdModuleData is the standard ModuleData implementation. It keeps mutable
// variables and read-only constants apart: reads see a merged view of both,
// writes land in Vars, and assigning to a name that is a constant is rejected.
//
// Populate it with Set (a variable) and SetConst (a constant); the compiler
// routes `export const NAME` through SetConst. A constant's binding cannot be
// reassigned through the module (`m.NAME = x` errors), though the value it refers
// to may still be mutable.
type StdModuleData struct {
	// Vars holds the module's mutable members.
	Vars Dict
	// Consts holds the module's read-only members. A key never appears in both.
	Consts Dict

	Funcs Dict
}

// StdModuleData satisfies ModuleData by value (its methods have value
// receivers), so a Go module may assign either `StdModuleData{…}` or a pointer.
var (
	_ ModuleData = StdModuleData{}
	_ ModuleData = (*StdModuleData)(nil)
)

// NewStdModuleData returns an empty StdModuleData ready to populate.
func NewStdModuleData() *StdModuleData {
	return &StdModuleData{Vars: Dict{}, Consts: Dict{}, Funcs: Dict{}}
}

// StdModuleDataFromDict builds a StdModuleData from a flat member dict, routing
// functions to Funcs and every other member (scalar values, types) to the
// read-only Consts bucket. This is the natural shape for a native module made of
// functions plus constants, so a Dict-based module migrates with a single wrap.
func StdModuleDataFromDict(members Dict) StdModuleData {
	o := StdModuleData{Vars: Dict{}, Consts: make(Dict, len(members)), Funcs: make(Dict, len(members))}
	for k, v := range members {
		if isModuleFunc(v) {
			o.Funcs[k] = v
		} else {
			o.Consts[k] = v
		}
	}
	return o
}

// merged returns a combined view of the variables, functions and constants. The
// three buckets hold disjoint keys, so the merge order is irrelevant.
func (o StdModuleData) merged() Dict {
	d := make(Dict, len(o.Vars)+len(o.Funcs)+len(o.Consts))
	for k, v := range o.Vars {
		d[k] = v
	}
	for k, v := range o.Funcs {
		d[k] = v
	}
	for k, v := range o.Consts {
		d[k] = v
	}
	return d
}

// isConst reports whether key names a constant.
func (o StdModuleData) isConst(key string) bool {
	_, ok := o.Consts[key]
	return ok
}

// isModuleFunc reports whether a value is a function (routed to Funcs). Types,
// classes and other callables are not — they are ordinary members.
func isModuleFunc(v Object) bool {
	switch v.(type) {
	case *CompiledFunction, *Function, *BuiltinFunction, *Func:
		return true
	}
	return false
}

// Type implements Object.
func (o StdModuleData) Type() ObjectType { return o.merged().Type() }

// ToString implements Object.
func (o StdModuleData) ToString() string { return o.merged().ToString() }

// Equal implements Object.
func (o StdModuleData) Equal(right Object) bool { return o.merged().Equal(right) }

// IsFalsy implements Object: the data is falsy when it holds nothing.
func (o StdModuleData) IsFalsy() bool {
	return len(o.Vars) == 0 && len(o.Funcs) == 0 && len(o.Consts) == 0
}

// Length implements LengthGetter.
func (o StdModuleData) Length() int { return len(o.Vars) + len(o.Funcs) + len(o.Consts) }

// IndexGet implements IndexGetter: constants shadow variables (they never
// coexist), then variables are consulted.
func (o StdModuleData) IndexGet(vm *VM, index Object) (Object, error) {
	key := index.ToString()
	switch key {
	case "@vars":
		return o.Vars, nil
	case "@consts":
		return o.Consts, nil
	case "@funcs":
		return o.Funcs, nil
	default:
		if v, ok := o.Consts[key]; ok {
			return v, nil
		}
		if v, ok := o.Funcs[key]; ok {
			return v, nil
		}
		return o.Vars.IndexGet(vm, index)
	}
}

// isFunc reports whether key names a function.
func (o StdModuleData) isFunc(key string) bool {
	_, ok := o.Funcs[key]
	return ok
}

// IndexSet implements IndexSetter: `module.name = x` writes only to a variable.
// A constant or a function cannot be reassigned this way (mutate them through
// `module.@consts` / `module.@funcs`, which expose the live dicts).
func (o StdModuleData) IndexSet(vm *VM, index, value Object) error {
	key := index.ToString()
	switch {
	case o.isConst(key):
		return ErrNotIndexAssignable.NewError("cannot assign to constant " + key + " (use .@consts)")
	case o.isFunc(key):
		// A function may be replaced by another function — this is how
		// `met mod.f(…)` extends it in place — but it cannot be clobbered by a
		// non-function value; mutate the bucket via .@funcs for that.
		if isModuleFunc(value) {
			o.Funcs[key] = value
			return nil
		}
		return ErrNotIndexAssignable.NewError("cannot assign to function " + key + " (use .@funcs)")
	}
	if o.Vars == nil {
		o.Vars = Dict{}
	}
	return o.Vars.IndexSet(vm, index, value)
}

// Set implements StringIndexSetter: it declares (or updates) a member, routing
// functions to Funcs and everything else to Vars (the three buckets stay
// disjoint). Use SetConst to declare a constant.
func (o StdModuleData) Set(key string, value Object) {
	delete(o.Consts, key)
	if isModuleFunc(value) {
		if o.Funcs == nil {
			o.Funcs = Dict{}
		}
		delete(o.Vars, key)
		o.Funcs[key] = value
		return
	}
	if o.Vars == nil {
		o.Vars = Dict{}
	}
	delete(o.Funcs, key)
	o.Vars[key] = value
}

// SetConst declares (or updates) a read-only constant, removing any variable or
// function of the same name so the three buckets stay disjoint.
func (o StdModuleData) SetConst(key string, value Object) {
	if o.Consts == nil {
		o.Consts = Dict{}
	}
	delete(o.Vars, key)
	delete(o.Funcs, key)
	o.Consts[key] = value
}

// ToDict implements ToDictConverter: the merged view of all members.
func (o StdModuleData) ToDict() Dict { return o.merged() }

// Keys implements KeysGetter.
func (o StdModuleData) Keys() Array { return o.merged().Keys() }

// Values implements ValuesGetter.
func (o StdModuleData) Values() Array { return o.merged().Values() }

// Items implements ItemsGetter.
func (o StdModuleData) Items(vm *VM, cb ItemsGetterCallback) error {
	return o.merged().Items(vm, cb)
}

// Iterate implements Iterabler.
func (o StdModuleData) Iterate(vm *VM, na *NamedArgs) Iterator {
	return o.merged().Iterate(vm, na)
}

// Print implements Printabler: the module data renders as its merged dict, so
// `repr(module)` shows the members transparently (the @vars/@consts/@funcs
// buckets are reached explicitly).
func (o StdModuleData) Print(state *PrinterState) error {
	return o.merged().Print(state)
}

// withCopies is o with its members of copies (a VM's copies of the builtins:
// Build) in place of their originals — a member reached through the
// namespace (time.Time read of time) the VM's own —, its dicts its own.
func (o StdModuleData) withCopies(copies map[Object]Object) StdModuleData {
	return StdModuleData{Vars: dictWithCopies(o.Vars, copies), Consts: dictWithCopies(o.Consts, copies),
		Funcs: dictWithCopies(o.Funcs, copies)}
}

// dictWithCopies is a copy of src with its members of copies in place of
// their originals (nil, nil).
func dictWithCopies(src Dict, copies map[Object]Object) Dict {
	if src == nil {
		return nil
	}
	out := make(Dict, len(src))
	for k, v := range src {
		if c := memberCopy(v, copies); c != nil {
			v = c
		}
		out[k] = v
	}
	return out
}

// memberCopy is the copy of a namespace's member v with methods: the one
// made for it already (copies), else one made now and recorded — a member
// with no builtin id of its own (gad.x) copied as the builtins are —; nil,
// not one with methods (a *Type of the process: copied when a VM changes it,
// VM.OwnType).
func memberCopy(v Object, copies map[Object]Object) Object {
	switch t := v.(type) {
	case *BuiltinObjType, *BuiltinFunctionWithMethods, *Func, *Type:
		if c, ok := copies[v]; ok {
			return c
		}
		var c Object
		switch t := t.(type) {
		case *BuiltinObjType:
			c = t.Copy()
		case *BuiltinFunctionWithMethods:
			c = t.Copy()
		case *Func:
			c = t.Copy()
		case *Type:
			if t.origin == nil {
				return nil
			}
			tc := t.Copy().(*Type)
			tc.origin = t.origin
			c = tc
		}
		if copies != nil {
			copies[v] = c
		}
		return c
	}
	return nil
}
