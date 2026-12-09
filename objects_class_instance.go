package gad

import (
	"fmt"
	"sort"
	"strconv"

	"github.com/gad-lang/gad/utils"
	"github.com/gad-lang/gad/zeroer"
)

const ObjectMethodsGetterFieldName = "__methods__"

var (
	_ Object                  = (*ClassInstance)(nil)
	_ Copier                  = (*ClassInstance)(nil)
	_ KeysGetter              = (*ClassInstance)(nil)
	_ ValuesGetter            = (*ClassInstance)(nil)
	_ ItemsGetter             = (*ClassInstance)(nil)
	_ IndexGetter             = (*ClassInstance)(nil)
	_ IndexSetter             = (*ClassInstance)(nil)
	_ ToDictConverter         = (*ClassInstance)(nil)
	_ IndexSetterUpdater      = (*ClassInstance)(nil)
	_ ObjectWithInBinOperator = (*ClassInstance)(nil)
	_ Printabler              = (*ClassInstance)(nil)
	_ NameCallerObject        = (*ClassInstance)(nil)
	_ CallerObject            = (*ClassInstance)(nil)
)

// ClassInstance is a live object of a Class. It holds the instance's field
// values (fields), one ClassInstance per parent class (parents, keyed by the
// parent alias) and a back-reference to its class. It implements the Object
// interface and dispatches method, property and field access through its class.
type ClassInstance struct {
	fields  Dict
	parents map[string]*ClassInstance
	class   *Class
}

// rawPropContainer marks *ClassInstance as a RawPropContainer: it already
// resolves its own properties (getters/setters declared in the class), so a
// *Prop returned by a field access is the final value, not an accessor to
// delegate to again.
func (*ClassInstance) rawPropContainer() {}

// Call on an instance is not a constructor entry point: instances are built via
// Class.Call / ClassInitiator. Calling a live instance is therefore an error.
func (o *ClassInstance) Call(Call) (Object, error) {
	return nil, ErrClassInstanceInitialized
}

var (
	_ Object       = (*ClassInitiator)(nil)
	_ CallerObject = (*ClassInitiator)(nil)
)

// ClassInitiator wraps the in-progress ClassInstance during construction. It is
// passed to every constructor as the `new` first parameter and is itself
// callable: a `new(; fields)` super-call dispatches to the matching constructor
// (or, when it re-enters the running one, to the default) to build the instance.
// newCallStack tracks the active constructor chain so that super-call recursion
// terminates at the default constructor.
type ClassInitiator struct {
	instance     *ClassInstance
	newCallStack []CallerObject
}

func (in *ClassInitiator) Type() ObjectType        { return TClassInitiator }
func (in *ClassInitiator) IsFalsy() bool           { return false }
func (in *ClassInitiator) Equal(right Object) bool { return Object(in) == right }
func (in *ClassInitiator) Name() string            { return "new" }

func (in *ClassInitiator) ToString() string {
	return "classInitiator of " + in.instance.class.FullName()
}

// Call dispatches to the matching constructor, passing the initiator as the
// `new` first argument. A super-call back into the running constructor falls to
// the default constructor (which initialises the instance), so construction
// terminates. It returns the constructed instance.
func (in *ClassInitiator) Call(c Call) (_ Object, err error) {
	cls := in.instance.class
	c.Args = append(Args{Array{in}}, c.Args...)
	caller, validate := cls.new.f.CallerMethodWithValidationCheckOfArgs(c.Args)

	if caller == nil {
		return nil, ErrConstructorMethodFound.NewErrorf("no constructor found for params types %s", c.Args.Types())
	}

	for i := len(in.newCallStack) - 1; i >= 0; i-- {
		if in.newCallStack[i] == caller {
			if types, _ := ParamTypesOfRawCaller(c.VM, caller); len(types) == 1 {
				// if default is overrided
				if caller != cls.new.f.defaul {
					caller = cls.new.f.defaul
					break
				}
			}
			return nil, ErrConstructorRecursiveCall.NewError(caller.ToString())
		}
	}

	c.SkipValidation = !validate

	in.newCallStack = append(in.newCallStack, caller)
	defer func() {
		in.newCallStack = in.newCallStack[:len(in.newCallStack)-1]
	}()

	if _, err = DoCall(caller, c); err != nil {
		return nil, err
	}
	return in.instance, nil
}

func (o *ClassInstance) Name() string {
	return o.ReprTypeName()
}

// acceptFieldValue validates (and, where needed, converts) the value v assigned
// to a typed field:
//
//   - An untyped field (no declared types) accepts anything.
//   - Nil is accepted (an explicit "unset"), matching the default for a field
//     that is not provided.
//   - A Dict passed for a field whose sole declared type is a class is
//     constructed into an instance of that class, so nested class fields
//     initialise recursively (`a Point` given `{x: 0, y: 0}` becomes a Point).
//   - Otherwise v must satisfy at least one declared type: an interface type via
//     structural satisfaction (CanAssignVM), a class type by being an instance of
//     it or a subclass, any other type by exact type equality.
//
// A value matching none of the declared types is rejected with a TypeError, so a
// typed field can never hold a value of the wrong type. The dict cloned for class
// construction leaves the caller's literal unmutated.
func acceptFieldValue(vm *VM, field *ClassField, v Object) (Object, error) {
	return acceptTyped(vm, field.Name, true, field.Types, field.Nullable, v)
}

// AcceptTypedValue is v as one of the types takes it (nullable: nil too) —
// what a typed field, var or const is given —: v itself when it is of one,
// else built into one (a dict into a class, a name into a member of an enum,
// an array into an array of classes, a NewValue made by the one type it may
// be made of); a TypeError for anything else, what saying what was given.
func AcceptTypedValue(vm *VM, what string, types FieldTypes, nullable bool, v Object) (Object, error) {
	return acceptTyped(vm, what, false, types, nullable, v)
}

// acceptTyped is AcceptTypedValue of the place name — a field's (field: said
// `field "name"`), else said as it is —, its words made only for an error.
func acceptTyped(vm *VM, name string, field bool, types FieldTypes, nullable bool, v Object) (Object, error) {
	what := func() string {
		if field {
			return "field " + strconv.Quote(name)
		}
		return name
	}
	if nv, ok := v.(*NewValue); ok {
		// new(…): of the one type of them it may be made of
		t, err := newValueType(what(), types)
		if err != nil {
			return nil, err
		}
		if v, err = nv.Make(vm, t); err != nil {
			return nil, err
		}
	}
	if len(types) == 0 {
		return v, nil // untyped: accepts anything
	}
	if v == Nil || v == nil {
		// nil is accepted only for a nullable field (`name? T`); a plain typed
		// field rejects it, like a non-nullable parameter.
		if nullable {
			return v, nil
		}
		return nil, ErrType.NewErrorf("%s expects %s, got nil", what(), types.String())
	}

	// Already of an accepted type: validate with the same value-based
	// assignability the parameter/`::` checker uses (AssignToType →
	// TypeAssigner.CanAssignVM) — an exact type, a subclass of a class type, or a
	// value structurally satisfying an interface type. The field accepts the union
	// of its declared types.
	// the common case first: a value of exactly one of the types — a builtin
	// (an Int of int), an instance of the class itself —, no assigner asked
	vt := v.Type()
	for _, t := range types {
		switch tt := t.(type) {
		case *BuiltinObjType:
			if k, ok := vt.(BuiltinObjTypeKey); ok && k == tt.TypeKey() {
				return v, nil
			}
		case *Class:
			if vt == ObjectType(tt) {
				return v, nil
			}
		}
	}
	for _, t := range types {
		if _, err := AssignToType(vm, v, t); err == nil {
			return v, nil
		}
	}

	// Not directly assignable: built into one of the declared types — a
	// key/value source (a dict, key-value array or any item-getter) into an
	// instance of a class, an array into an array of classes item by item —,
	// recursively (github.com/gad-lang/gad issue #4).
	for _, t := range types {
		out, ok, err := buildFieldValue(vm, t, v)
		if err != nil {
			return nil, err
		}
		if ok {
			return out, nil
		}
	}
	return nil, ErrType.NewErrorf("%s expects %s, got %s", what(), types.String(), v.Type().Name())
}

// newValueType is the type of types a NewValue given to what is made of:
// the one that may be called — a class, a list type —, nil excluded.
func newValueType(what string, types FieldTypes) (Object, error) {
	var found Object
	for _, t := range types {
		if _, ok := t.(CallerObject); !ok || t == TNil {
			continue
		}
		if found != nil {
			return nil, ErrType.NewErrorf("new(…) given to %s: its type is one of several (%s): write the one to make",
				what, types.String())
		}
		found = t
	}
	if found == nil {
		return nil, ErrType.NewErrorf("new(…) given to %s: no type of it to make (%s)", what, types.String())
	}
	return found, nil
}

// buildFieldValue builds v into a value of the type t, when it can: a
// key/value source into an instance of a class (its fields built the same
// way, recursively), an array into an array of the array type t — each item
// by the element types, nested to its depth. ok is false when t takes no such
// value.
func buildFieldValue(vm *VM, t TypeAssigner, v Object) (out Object, ok bool, err error) {
	// a type that makes its values of another (an enum: a member by its name
	// or its value); what it does not take, the other types of the field may
	if out, ok, _ := transformBy(vm, t, v); ok {
		return out, true, nil
	}
	switch tt := t.(type) {
	case *Class:
		src, isDict := asTransformDict(vm, v)
		if !isDict {
			return nil, false, nil
		}
		clone := make(Dict, len(src))
		for k, val := range src {
			clone[k] = val
		}
		inst, err := tt.NewInstanceWithFields(vm, clone)
		if err != nil {
			return nil, false, err
		}
		return inst, true, nil
	case *ArrayType:
		return buildArray(vm, tt, v, tt.Depth)
	case *BuiltinObjType:
		// a whole number into a float or a decimal: no value lost
		// (`top float = 20`)
		switch tt.TypeKey() {
		case TFloat:
			switch n := v.(type) {
			case Int:
				return Float(n), true, nil
			case Uint:
				return Float(n), true, nil
			}
		case TDecimal:
			switch n := v.(type) {
			case Int:
				return DecimalFromInt(n), true, nil
			case Uint:
				return DecimalFromUint(n), true, nil
			}
		}
	}
	return nil, false, nil
}

// buildArray builds v, an array nested depth levels, into one of the array
// type t: each leaf as it is when an element type takes it, else built into
// one (a class from a dict).
func buildArray(vm *VM, t *ArrayType, v Object, depth int) (Object, bool, error) {
	if depth == 0 {
		resolve := elemResolver(vm, t.Elem, t.Bound)
		var types []TypeAssigner
		for _, sym := range t.Elem {
			o, err := resolve(sym)
			if err != nil {
				return nil, false, err
			}
			if ta, ok := o.(TypeAssigner); ok {
				types = append(types, ta)
			}
		}
		for _, et := range types {
			if _, err := AssignToType(vm, v, et); err == nil {
				return v, true, nil
			}
		}
		for _, et := range types {
			out, ok, err := buildFieldValue(vm, et, v)
			if err != nil || ok {
				return out, ok, err
			}
		}
		return nil, false, nil
	}
	arr, ok := v.(Array)
	if !ok {
		return nil, false, nil
	}
	out := make(Array, len(arr))
	for i, item := range arr {
		built, ok, err := buildArray(vm, t, item, depth-1)
		if err != nil || !ok {
			return nil, ok, err
		}
		out[i] = built
	}
	return out, true, nil
}

// applyInitFields runs an initFields callable (nil is a no-op) and applies the
// key-value array (or dict) of computed defaults it returns into dst. It is used
// both for a class's own initFields and for each pulled-in mixin's.
func applyInitFields(vm *VM, initFields CallerObject, dst Dict) error {
	if initFields == nil {
		return nil
	}
	ret, err := initFields.Call(Call{SkipValidation: true, VM: vm})
	if err != nil {
		return ErrNewClassInstance.NewErrorf("initialize field defaults: %v", err)
	}
	switch r := ret.(type) {
	case KeyValueArray:
		r = r.Normalized() // its resets applied (one built in Go may hold them)
		for _, kv := range r {
			dst[kv.K.ToString()] = kv.V
		}
	case Dict:
		for k, v := range r {
			dst[k] = v
		}
	}
	return nil
}

func (o *ClassInstance) Init(vm *VM, fields Dict) (err error) {
	o.fields = make(Dict, len(o.class.fieldsMap))
	o.parents = make(map[string]*ClassInstance, len(o.class.parents))

	parentsFields, _ := fields["@parents"].(Dict)

	if parentsFields != nil {
		delete(fields, "@parents")
	}

	// Mixin field defaults are initialised first, in declaration order starting
	// from the parent mixins (the deduplicated flattening), before the class's own
	// initFields; an explicitly provided value below still wins.
	for _, m := range o.class.mixinsFlat {
		if err = applyInitFields(vm, m.initFields, o.fields); err != nil {
			return
		}
	}

	// initFields computes the non-literal, non-ComputedExpr field defaults with a
	// single call and returns them as a key-value array; apply each into o.fields.
	// Runs before the passed fields below, so an explicitly provided value wins.
	if err = applyInitFields(vm, o.class.initFields, o.fields); err != nil {
		return
	}
	// the defaults computed — the mixins', the class's —, of the types of
	// their fields as a value given is (acceptFieldValue)
	for name, v := range o.fields {
		if o.fields[name], err = o.acceptDefault(vm, name, v); err != nil {
			return
		}
	}

	// [autoGroupKeys]: the fields of a group (`{ … }` in the body: the field
	// $N, its class anonymous) given flat — the record's own keys —, not
	// under $N: they go to it (MetaAutoGroupKeys)
	auto := o.class.AutoGroupKeys()
	var groupFields map[string]Dict

	for name, v := range fields {
		if _, declaredHere := o.class.fieldsMap[name]; auto && !declaredHere {
			if g := o.class.groupDeclaring(name); g != nil {
				if groupFields == nil {
					groupFields = map[string]Dict{}
				}
				if groupFields[g.Name] == nil {
					groupFields[g.Name] = Dict{}
				}
				groupFields[g.Name][name] = v
				continue
			}
		}
		// Go-style promoted (anonymous-field) routing: a passed field that this
		// class does not declare itself, but a parent does, is set on that
		// embedded parent instance so the promoted accessor and the parent's
		// inherited methods share one value.
		if fd, declaredHere := o.class.fieldsMap[name]; !declaredHere {
			if parent := o.class.parentDeclaringField(name); parent != nil {
				pf, _ := parentsFields[parent.Alias].(Dict)
				if pf == nil {
					pf = Dict{}
					if parentsFields == nil {
						parentsFields = Dict{}
					}
					parentsFields[parent.Alias] = pf
				}
				pf[name] = v
				continue
			}
		} else if v, err = acceptFieldValue(vm, fd, v); err != nil {
			return err
		}
		o.fields[name] = v
	}

	// [autoGroupKeys]: each group an instance of its class — its fields
	// given, else their defaults —, unless it was given whole; an optional
	// one (`? { … }`) none of whose fields is given, none
	for name, field := range o.class.fieldsMap {
		if !auto || !IsGroupFieldName(name) || len(field.Types) != 1 {
			continue
		}
		if _, given := o.fields[name]; given {
			continue
		}
		if field.Nullable && len(groupFields[name]) == 0 {
			continue
		}
		if cls, ok := field.Types[0].(*Class); ok {
			// (a group's class resolves its own groups' keys as its owner)
			if !cls.AutoGroupKeys() {
				cls.SetAutoGroupKeys(true)
			}
			if o.fields[name], err = cls.NewInstanceWithFields(vm, groupFields[name]); err != nil {
				return
			}
		}
	}

	for name, field := range o.class.fieldsMap {
		if _, ok := o.fields[name]; !ok {
			if field.Value == nil {
				o.fields[name] = Nil
			} else {
				var v Object
				switch t := field.Value.(type) {
				case *ComputedValue:
					if v, err = DoCall(t.CallerObject, Call{VM: vm}); err != nil {
						return
					}
				default:
					v = field.Value
				}
				// a default of the type of its field, as a value given
				if o.fields[name], err = o.acceptDefault(vm, name, v); err != nil {
					return
				}
			}
		}
	}

	for _, parent := range o.class.parents {
		fields, _ := parentsFields[parent.Alias].(Dict)

		if o.parents[parent.Alias], err = parent.Type.NewInstanceWithFields(vm, fields); err != nil {
			return
		}
	}

	// [override]: the parents see the fields it declares again
	for name, field := range o.class.fieldsMap {
		if field.IsOverride() {
			if err = o.overrideParents(vm, name, o.fields[name]); err != nil {
				return
			}
		}
	}
	return
}

func (o *ClassInstance) ReprTypeName() string {
	return "class instance of " + ReprQuote(o.class.FullName())
}

func (o *ClassInstance) Instances() func(yield func(instance *ClassInstance) bool) {
	return func(yield func(*ClassInstance) bool) {
		o.instances(yield)
	}
}

// instances yields o, then each parent's instances — its own parents', and
// theirs (a field or a method of a grandparent: `C { *P }`, `P { *G }`) —,
// the nearest first; false when yield stopped.
func (o *ClassInstance) instances(yield func(*ClassInstance) bool) bool {
	if !yield(o) {
		return false
	}
	for i := len(o.class.parents) - 1; i >= 0; i-- {
		p := o.parents[o.class.parents[i].Alias]
		if p == nil {
			continue
		}
		if !p.instances(yield) {
			return false
		}
	}
	return true
}

func (o *ClassInstance) WalkInstances(cb func(path []*ClassInstance, instance *ClassInstance) (mode utils.WalkMode)) {
	utils.Walk(o,
		func(e *ClassInstance, cb func(*ClassInstance) utils.WalkMode) bool {
			var mode utils.WalkMode
			// the parents of the instance visited, e — not of o: those of o
			// again and again would never end
			for i := len(e.class.parents) - 1; i >= 0; i-- {
				mode = cb(e.parents[e.class.parents[i].Alias])
				switch mode {
				case utils.WalkModeBreak:
					return false
				case utils.WalkModeSkipSiblings:
					return true
				}
			}
			return true
		}, cb)
}

func (o *ClassInstance) Type() ObjectType {
	return o.class
}

func (o *ClassInstance) Fields() Dict {
	return o.fields
}

func (o *ClassInstance) Parents() (d Dict) {
	d = make(Dict, len(o.parents))
	for name, instance := range o.parents {
		d[name] = instance
	}
	return d
}

func (o *ClassInstance) ToString() string {
	return o.class.Name() + o.fields.Filter(func(k string, v Object) bool {
		return !zeroer.IsZero(v)
	}).ToString()
}

// CopyInstance copy this instance.
func (o ClassInstance) CopyInstance() *ClassInstance {
	o.fields = Copy(o.fields)
	o.parents = make(map[string]*ClassInstance, len(o.parents))
	for k, v := range o.parents {
		o.parents[k] = v.CopyInstance()
	}
	return &o
}

// Copy implements Copier interface.
func (o *ClassInstance) Copy() Object {
	return o.CopyInstance()
}

// DeepCopyInstance deep copy this instance.
func (o ClassInstance) DeepCopyInstance(vm *VM) (_ *ClassInstance, err error) {
	if o.fields, err = DeepCopy(vm, o.fields); err != nil {
		return
	}

	o.parents = make(map[string]*ClassInstance, len(o.parents))

	for k, v := range o.parents {
		if o.parents[k], err = v.DeepCopyInstance(vm); err != nil {
			return
		}
	}

	return &o, nil
}

// DeepCopy implements DeepCopier interface.
func (o *ClassInstance) DeepCopy(vm *VM) (r Object, err error) {
	return o.DeepCopyInstance(vm)
}

func (o *ClassInstance) ResolveProperty(name string) (inst *ClassInstance, p *ClassProperty) {
	for inst = range o.Instances() {
		if p = inst.class.propertiesMap[name]; p != nil {
			return
		}
	}
	inst = nil
	return
}

func (o *ClassInstance) WalkProperty(name string, f func(inst *ClassInstance, p *ClassProperty) (next bool)) {
	for inst := range o.Instances() {
		if p := inst.class.propertiesMap[name]; p != nil {
			if !f(inst, p) {
				return
			}
		}
	}
}

func (o *ClassInstance) ResolveField(name string) (inst *ClassInstance) {
	for inst = range o.Instances() {
		if _, ok := inst.fields[name]; ok {
			return inst
		}
	}
	// [autoGroupKeys]: a field of a group (`{ … }`: $N) is the record's own
	if o.class.AutoGroupKeys() {
		for gname, v := range o.fields {
			if !IsGroupFieldName(gname) {
				continue
			}
			if g, ok := v.(*ClassInstance); ok {
				if inst := g.ResolveField(name); inst != nil {
					return inst
				}
			}
		}
	}
	return nil
}

// IsGroupFieldName says name is a group's: `$N`, the field a `{ … }` of a
// class's body is (its class anonymous).
func IsGroupFieldName(name string) bool {
	if len(name) < 2 || name[0] != '$' {
		return false
	}
	for _, r := range name[1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// groupDeclaring is the group field ($N) of t whose class declares the field
// name — or a group of it does —; nil when none does.
func (t *Class) groupDeclaring(name string) *ClassField {
	for gname, f := range t.fieldsMap {
		if !IsGroupFieldName(gname) || len(f.Types) != 1 {
			continue
		}
		if cls, ok := f.Types[0].(*Class); ok {
			if _, declared := cls.fieldsMap[name]; declared || cls.groupDeclaring(name) != nil {
				return f
			}
		}
	}
	return nil
}

func (o *ClassInstance) GetFieldValue(vm *VM, name string) (Object, error) {
	if p, wo := o.GetPropertyGetter(name); p != nil {
		return YieldCall(p, &Call{VM: vm}), nil
	} else if wo {
		return nil, NewStructPropertyInstanceError(name, "write only")
	}

	if inst := o.ResolveField(name); inst != nil {
		return inst.fields[name], nil
	}

	return nil, ErrInvalidIndex.NewError(name)
}

func (o *ClassInstance) SetFieldValue(vm *VM, name string, value Object) error {
	if p, valid := o.GetPropertySetter(name, value.Type()); p != nil {
		_, err := Val(p.Call(Call{VM: vm, Args: Args{Array{value}}}))
		return err
	} else if valid {
		return NewStructPropertyInstanceError(name, "no has setter")
	}

	inst := o.ResolveField(name)
	if inst == nil {
		inst = o
	}
	// a typed field takes a value of its type — built into it as a value
	// given to the constructor is (acceptFieldValue) —, nothing else
	fd := inst.class.fieldsMap[name]
	if fd != nil {
		v, err := acceptFieldValue(vm, fd, value)
		if err != nil {
			return err
		}
		value = v
	}
	inst.fields[name] = value
	if fd != nil && fd.IsOverride() {
		return inst.overrideParents(vm, name, value)
	}
	return nil
}

// overrideParents sets the field name of the parents of o that declare it
// to v — o's field `[override]`, declared again —: a method of a parent reads
// it as o has it. Each parent takes it by its own type.
func (o *ClassInstance) overrideParents(vm *VM, name string, v Object) error {
	for _, p := range o.parents {
		if p == nil {
			continue
		}
		inst := p.ResolveField(name)
		if inst == nil {
			continue
		}
		pv := v
		if fd := inst.class.fieldsMap[name]; fd != nil {
			var err error
			if pv, err = acceptFieldValue(vm, fd, v); err != nil {
				return fmt.Errorf("[override] %s.%s over %s: %w", o.class.Name(), name, inst.class.Name(), err)
			}
		}
		inst.fields[name] = pv
	}
	return nil
}

// acceptDefault is the default v of the field name of o as its type takes it
// (acceptFieldValue): a default nil — no default — is left nil, its field
// given or not.
func (o *ClassInstance) acceptDefault(vm *VM, name string, v Object) (Object, error) {
	fd := o.class.fieldsMap[name]
	if fd == nil || v == nil || v == Nil {
		return v, nil
	}
	out, err := acceptFieldValue(vm, fd, v)
	if err != nil {
		return nil, fmt.Errorf("the default of %s.%s: %w", o.class.Name(), name, err)
	}
	return out, nil
}

func (o *ClassInstance) Methods() *IndexGetProxy {
	names := func() []string {
		var (
			s = make([]string, len(o.class.methodsMap))
			i int
		)
		for name := range o.class.methodsMap {
			s[i] = name
			i++
		}

		sort.Strings(s)

		return s
	}

	toArray := func() Array {
		arr := make(Array, len(o.class.methodsMap))

		for i, name := range names() {
			arr[i] = o.class.methodsMap[name]
		}
		return arr
	}

	return &IndexGetProxy{
		ToStrFunc: func() string {
			return toArray().ToString()
		},
		PrintFunc: func(s *PrinterState) error {
			return toArray().Print(s)
		},
		IterateFunc: func(vm *VM, na *NamedArgs) Iterator {
			return toArray().Iterate(vm, na)
		},
		GetIndexFunc: func(vm *VM, index Object) (value Object, err error) {
			name := index.ToString()
			if m := o.GetMethod(name); m != nil {
				return m, nil
			}
			return nil, ErrInvalidIndex.NewError(name)
		},
		CallNameFunc: func(name string, c Call) (Object, error) {
			if m := o.GetMethod(name); m != nil {
				return YieldCall(m, &c), nil
			}
			return nil, ErrInvalidIndex.NewError(name)
		},
	}
}

func (o *ClassInstance) Parent(name string) *ClassInstance {
	return o.parents[name]
}

// IndexSet implements Object interface.
func (o *ClassInstance) IndexSet(vm *VM, index, value Object) (err error) {
	return o.SetFieldValue(vm, index.ToString(), value)
}

// IndexGet implements Object interface.
func (o *ClassInstance) IndexGet(vm *VM, index Object) (Object, error) {
	name := index.ToString()
	switch name {
	case "@parents":
		return o.Parents(), nil
	}
	v, err := o.GetFieldValue(vm, name)
	if err != nil {
		// `inst.method`: the method, bound to the instance
		if m := o.GetMethod(name); m != nil {
			return m, nil
		}
	}
	return v, err
}

// indexGetTyped is `inst.name[A, B]` (issue #23): its generic method bound to
// the types, or what its generic property's getter, bound to them, gives. It
// reports false when name is neither.
func (o *ClassInstance) indexGetTyped(vm *VM, name string, types Object) (_ Object, handled bool, err error) {
	if inst, m := o.ResolveMethod(name); m != nil {
		g := m.f.genericFunc()
		if g == nil {
			return
		}
		var b Object
		if b, err = g.BindTypes(vm, types); err != nil {
			return nil, true, err
		}
		b.(*CompiledFunction).receiverBound = true
		return &Function{
			FuncName: name,
			ToStringFunc: func() string {
				return ReprQuote("structInstanceMethod of " + o.class.ToString() + "#" + name + types.ToString())
			},
			Value: func(c Call) (Object, error) {
				c.Args = append([]Array{{inst}}, c.Args...)
				return YieldCall(b.(CallerObject), &c), nil
			},
		}, true, nil
	}
	var (
		g    *CompiledFunction
		inst *ClassInstance
	)
	o.WalkProperty(name, func(i *ClassInstance, p *ClassProperty) bool {
		if g = p.f.genericGetter(); g != nil {
			inst = i
			return false
		}
		return true
	})
	if g == nil {
		return
	}
	var b Object
	if b, err = g.BindTypes(vm, types); err != nil {
		return nil, true, err
	}
	b.(*CompiledFunction).receiverBound = true
	v, err := vm.Call(b, Args{{inst}}, nil)
	return v, true, err
}

// BinOpIn implements the `in` operator (ObjectWithInBinOperator): reports
// whether v names a property or a field of the instance, including fields
// inherited from parent instances. Membership is checked structurally, without
// invoking any property getter.
func (o *ClassInstance) BinOpIn(_ *VM, v Object) (Object, error) {
	name := v.ToString()
	if _, ok := o.GetPropertyGetter(name); ok {
		return True, nil
	}
	return Bool(o.ResolveField(name) != nil), nil
}

// Equal implements Object interface.
func (o *ClassInstance) Equal(right Object) bool {
	v, ok := right.(*ClassInstance)
	if !ok {
		return false
	}
	return o.class.Equal(v.class) && o.fields.Equal(v.fields)
}

// IsFalsy implements Object interface.
func (o *ClassInstance) IsFalsy() bool {
	return len(o.fields) == 0
}

func (o *ClassInstance) Items(vm *VM, cb ItemsGetterCallback) (err error) {
	if !o.class.OrderedFields {
		return o.fields.Items(vm, cb)
	}
	for i, name := range o.fieldNames() {
		if err = cb(i, &KeyValue{Str(name), o.fields[name]}); err != nil {
			return
		}
	}
	return
}

// fieldNames are the names of its fields in its class's order (FieldNames),
// then the ones its class does not declare (set at run time), by name.
func (o *ClassInstance) fieldNames() []string {
	names := o.class.FieldNames()
	declared := make(map[string]bool, len(names))
	for _, n := range names {
		declared[n] = true
	}
	var extra []string
	for n := range o.fields {
		if !declared[n] {
			extra = append(extra, n)
		}
	}
	sort.Strings(extra)
	return append(names, extra...)
}

func (o *ClassInstance) Keys() Array {
	if !o.class.OrderedFields {
		return o.fields.Keys()
	}
	names := o.fieldNames()
	arr := make(Array, len(names))
	for i, name := range names {
		arr[i] = Str(name)
	}
	return arr
}

func (o *ClassInstance) Values() Array {
	if !o.class.OrderedFields {
		return o.fields.Values()
	}
	names := o.fieldNames()
	arr := make(Array, len(names))
	for i, name := range names {
		arr[i] = o.fields[name]
	}
	return arr
}

// orderedEntries are its fields and its parents', in the order the classes
// declare them — the parents' first, a name once (the nearest wins) —: what
// an instance of a class with OrderedFields prints.
func (o *ClassInstance) orderedEntries() (entries PrintStateDictEntries) {
	seen := map[string]bool{}
	var walk func(inst *ClassInstance)
	walk = func(inst *ClassInstance) {
		// in the order of the class's @flat (Class.walkFlat)
		inst.class.walkFlat(func(name string) {
			if v, ok := inst.fields[name]; ok && !seen[name] {
				seen[name] = true
				entries = append(entries, &PrintStateDictEntry{name, v})
			}
		}, func(i int) {
			p := inst.class.parents[i]
			name := p.Alias
			if name == "" {
				name = p.Type.Name()
			}
			if pi := inst.parents[name]; pi != nil {
				walk(pi)
			}
		})
	}
	walk(o)
	// what no class declares (set at run time): after, by name
	var extra []string
	for n := range o.fields {
		if !seen[n] {
			extra = append(extra, n)
		}
	}
	sort.Strings(extra)
	for _, n := range extra {
		entries = append(entries, &PrintStateDictEntry{n, o.fields[n]})
	}
	// a name its own and a parent's: the value is its own, placed where the
	// parent declares it
	for _, e := range entries {
		if v, ok := o.fields[e.Name]; ok {
			e.Value = v
		}
	}
	return
}

func (o *ClassInstance) ResolveMethod(name string) (inst *ClassInstance, m *ClassMethod) {
	for inst = range o.Instances() {
		if m = inst.class.methodsMap[name]; m != nil {
			return
		}
	}
	inst = nil
	return
}

func (o *ClassInstance) GetMethod(name string) CallerObject {
	if inst, m := o.ResolveMethod(name); m != nil {
		return &Function{
			FuncName: name,
			ToStringFunc: func() string {
				return ReprQuote("structInstanceMethod of " + o.class.ToString() + "#" + name)
			},
			Value: func(c Call) (Object, error) {
				c.Args = append([]Array{{inst}}, c.Args...)
				return YieldCall(m, &c), nil
			},
		}
	}
	return nil
}

func (o *ClassInstance) GetPropertySetter(name string, typ ObjectType) (handler CallerObject, valid bool) {
	o.WalkProperty(name, func(inst *ClassInstance, p *ClassProperty) bool {
		valid = true
		if f, _ := p.f.CallerMethodWithValidationCheckOfArgsTypes(ObjectTypeArray{o.class, typ}); f != nil {
			handler = &Function{
				FuncName: name,
				ToStringFunc: func() string {
					return ReprQuote("structInstancePropertySetter of " + o.class.ToString() + "#" + name + " as " + f.ToString())
				},
				Value: func(c Call) (Object, error) {
					c.Args = append([]Array{{inst}}, c.Args...)
					return YieldCall(f, &c), nil
				},
			}
			return false
		}
		return true
	})
	return
}

func (o *ClassInstance) GetPropertyGetter(name string) (handler CallerObject, valid bool) {
	o.WalkProperty(name, func(inst *ClassInstance, p *ClassProperty) bool {
		valid = true
		if f, _ := p.f.CallerMethodWithValidationCheckOfArgsTypes(ObjectTypeArray{o.class}); f != nil {
			handler = &Function{
				FuncName: name,
				ToStringFunc: func() string {
					return ReprQuote("structInstancePropertyGetter of " + o.class.ToString() + "#" + name + " as " + f.ToString())
				},
				Value: func(c Call) (Object, error) {
					c.Args = append([]Array{{inst}}, c.Args...)
					return YieldCall(f, &c), nil
				},
			}
			return false
		}
		return true
	})
	return
}

func (o *ClassInstance) CallName(name string, c Call) (_ Object, err error) {
	switch name {
	case "@print":
		return Nil, o.CallPrint(c)
	case "@new":
		c.Args = append(Args{Array{o}}, c.Args...)
		return o.class.Construct(c)
	}

	if m := o.GetMethod(name); m != nil {
		return YieldCall(m, &c), nil
	}
	var v Object
	if v, err = o.IndexGet(c.VM, Str(name)); err != nil {
		return
	}
	if Callable(v) {
		return YieldCall(v.(CallerObject), &c), nil
	}
	return nil, ErrNotCallable.NewError("func " + strconv.Quote(name) + " of type " + v.Type().Name())
}

func (o *ClassInstance) Cast(t ObjectType) *ClassInstance {
	for inst := range o.Instances() {
		if inst.class == t {
			return inst
		}
	}
	return nil
}

func (o *ClassInstance) CastTo(_ *VM, t ObjectType) (Object, error) {
	if inst := o.Cast(t); inst != nil {
		return inst, nil
	}
	return nil, ErrIncompatibleCast
}

// AssignTo makes *ClassInstance a TypeAssigner: obj is assignable to `to` when
// the instance's class (or one of its parents) is the target type. Returns obj
// unchanged (unlike CastTo, which returns the up-cast instance).
func (o *ClassInstance) AssignTo(_ *VM, obj Object, to TypeAssigner) (Object, error) {
	if tot, ok := to.(ObjectType); ok && o.Cast(tot) != nil {
		return obj, nil
	}
	return nil, ErrIncompatibleCast
}

func (o *ClassInstance) ToDict() (d Dict) {
	d = Copy(o.fields)
	o.WalkInstances(func(path []*ClassInstance, instance *ClassInstance) (mode utils.WalkMode) {
		for name, value := range instance.fields {
			if d[name] == nil {
				d[name] = value
			}
		}
		return
	})
	return
}

func (o *ClassInstance) UpdateIndexSetter(out StringIndexSetter) {
	for k, v := range o.ToDict() {
		out.Set(k, v)
	}
}

// Print writes the instance (issue #25): its text `P{x: 1}`; its literal,
// the constructor's call `P(;x=1)` (gad code); its repr `‹P: {x: ‹int: 1›}›`.
// Its fields in the order the class declares them (sorted by name when it
// does not keep one), the nil and zero ones (falsy) only with the option
// zeros; the class by its full name with typesAsFullNames.
func (o *ClassInstance) Print(state *PrinterState) error {
	var entries PrintStateDictEntries
	if o.class.OrderedFields {
		entries = o.orderedEntries()
	} else {
		d := o.ToDict()
		for k, v := range d {
			entries = append(entries, &PrintStateDictEntry{k, v})
		}
		entries.Sort(PrintStateOptionSortTypeAscending)
	}
	if !state.options.IsZeros() {
		kept := entries[:0:0]
		for _, e := range entries {
			if e.Value != nil && !e.Value.IsFalsy() {
				kept = append(kept, e)
			}
		}
		entries = kept
	}
	name := o.class.Name()
	if state.options.IsTypesAsFullNames() {
		name = o.class.FullName()
	}
	switch {
	case state.IsRepr:
		defer state.WrapReprString(name)()
		return state.PrintDictEntriesInOrder(entries)
	case state.IsLiteral():
		state.WriteString(name)
		kva := make(KeyValueArray, len(entries))
		for i, e := range entries {
			kva[i] = &KeyValue{K: Str(e.Name), V: e.Value}
		}
		return kva.Print(state)
	default:
		state.WriteString(name)
		return state.PrintDictEntriesInOrder(entries)
	}
}

func (o *ClassInstance) CallPrint(c Call) (err error) {
	var (
		state = &Arg{
			Name:          "printerState",
			TypeAssertion: TypeAssertionFromTypes(TPrinterState),
		}
	)

	if err = c.Args.Destructure(state); err != nil {
		return
	}
	return o.Print(state.Value.(*PrinterState))
}

// ClassInstanceMethod is a ClassMethod bound to a receiver instance. Calling it
// prepends `this` to the arguments and dispatches to the method's typed
// overloads.
type ClassInstanceMethod struct {
	this   *ClassInstance
	method *ClassMethod
}

func (m *ClassInstanceMethod) Call(c Call) (Object, error) {
	c.Args = append([]Array{{m.this}}, c.Args...)
	return m.method.f.Call(c)
}

func (m *ClassInstanceMethod) Equal(right Object) bool {
	if r, _ := right.(*ClassInstanceMethod); r == m {
		return true
	}
	return false
}

func (m *ClassInstanceMethod) IsFalsy() bool {
	return false
}

func (m *ClassInstanceMethod) Type() ObjectType {
	return TClassInstanceMethod
}

func (m *ClassInstanceMethod) Name() string {
	return m.method.name
}

func (m *ClassInstanceMethod) FullName() string {
	return m.method.FullName()
}

func (m *ClassInstanceMethod) FuncSpecName() string {
	return "class instance method " + ReprQuote(m.FullName())
}

func (m *ClassInstanceMethod) ToString() string {
	return m.String()
}

func (m *ClassInstanceMethod) String() string {
	return string(MustToStr(nil, m))
}

func (m *ClassInstanceMethod) Print(state *PrinterState) (err error) {
	return m.method.f.PrintFuncWrapper(state, m)
}

var (
	_ Object       = (*ClassInstancePropertyGetter)(nil)
	_ CallerObject = (*ClassInstancePropertyGetter)(nil)
	_ IndexGetter  = (*ClassInstancePropertyGetter)(nil)
)

// ClassInstancePropertyGetter is a ClassProperty's getter bound to a receiver
// instance. h is the resolved zero-arg `(this)` getter overload; calling the
// getter (or indexing into it) invokes h with `this`.
type ClassInstancePropertyGetter struct {
	this *ClassInstance
	p    *ClassProperty
	h    *TypedCallerMethod
}

func (m *ClassInstancePropertyGetter) Call(c Call) (Object, error) {
	c.Args = Args{Array{m.this}}
	return m.h.Call(c)
}

func (m *ClassInstancePropertyGetter) Name() string {
	return m.p.name
}

func (m *ClassInstancePropertyGetter) Equal(right Object) bool {
	if r, _ := right.(*ClassInstancePropertyGetter); r != nil {
		return r == m || (m.this.Equal(r.this) && m.p.Equal(r.p))
	}
	return false
}

func (m *ClassInstancePropertyGetter) IsFalsy() bool {
	return false
}

func (m *ClassInstancePropertyGetter) Type() ObjectType {
	return TClassInstancePropertyGetter
}

func (m *ClassInstancePropertyGetter) String() string {
	return string(MustToStr(nil, m))
}

func (m *ClassInstancePropertyGetter) ToString() string {
	return string(MustToStr(nil, m))
}

func (m *ClassInstancePropertyGetter) Print(state *PrinterState) (err error) {
	return state.WriteString(fmt.Sprintf("ClassInstancePropertyGetter %s of %v", ReprQuote(m.Name()), ReprQuote(fmt.Sprintf("%s %p", m.this.class.FullName(), m.this))))
}

func (m *ClassInstancePropertyGetter) IndexGet(vm *VM, index Object) (value Object, err error) {
	key := index.ToString()
	switch key {
	case "this":
		return m.this, nil
	case "property":
		return m.p, nil
	case "caller":
		return m.h, nil
	default:
		return nil, ErrInvalidIndex.NewError(index.ToString())
	}
}

var (
	_ Object      = (*ClassInstancePropertySetter)(nil)
	_ IndexGetter = (*ClassInstancePropertySetter)(nil)
)

// ClassInstancePropertySetter is a ClassProperty's setter bound to a receiver
// instance. Its Set method dispatches to the matching `(this, value)` setter
// overload, using vm for the call.
type ClassInstancePropertySetter struct {
	p    *ClassProperty
	this *ClassInstance
	vm   *VM
}

func (m *ClassInstancePropertySetter) Set(v Object) (err error) {
	return m.this.SetFieldValue(m.vm, m.p.name, v)
}

func (m *ClassInstancePropertySetter) Name() string {
	return m.p.name
}

func (m *ClassInstancePropertySetter) Equal(right Object) bool {
	if r, _ := right.(*ClassInstancePropertySetter); r != nil {
		return r == m || (m.this.Equal(r.this) && m.p.name == r.p.name)
	}
	return false
}

func (m *ClassInstancePropertySetter) IsFalsy() bool {
	return false
}

func (m *ClassInstancePropertySetter) Type() ObjectType {
	return TClassInstancePropertySetter
}

func (m *ClassInstancePropertySetter) String() string {
	return string(MustToStr(nil, m))
}

func (m *ClassInstancePropertySetter) ToString() string {
	return string(MustToStr(nil, m))
}

func (m *ClassInstancePropertySetter) Print(state *PrinterState) (err error) {
	return state.WriteString(fmt.Sprintf("ClassInstancePropertySetter %s of %v", ReprQuote(m.p.name), ReprQuote(fmt.Sprintf("%s %p", m.this.class.FullName(), m.this))))
}

func (m *ClassInstancePropertySetter) IndexGet(vm *VM, index Object) (value Object, err error) {
	key := index.ToString()
	switch key {
	case "name":
		return Str(m.p.name), err
	case "this":
		return m.this, nil
	default:
		return nil, ErrInvalidIndex.NewError(index.ToString())
	}
}
