package gad

// TypeAssigner is a value that can decide whether another value is assignable to
// it — the abstraction behind parameter/field type checking. An ObjectType
// assigns by type (assignability), a *MethodInterface by a structural
// `implements` check, and a *Interface by structural satisfaction.
type TypeAssigner interface {
	Object
	// AssignTo returns obj when obj (of the receiver's kind) is assignable to
	// `to`, otherwise an error (ErrIncompatibleCast). It returns obj unchanged on
	// success (the value already satisfies the target).
	AssignTo(vm *VM, obj Object, to TypeAssigner) (Object, error)

	// CanAssign returns if obj can assign to this
	CanAssign(obj Object) (bool, error)
}

// vmCanAssigner is an optional refinement of TypeAssigner for structural types
// whose assignability check needs the VM (e.g. to resolve a callable's
// signatures). ParamType.Accept prefers CanAssignVM over CanAssign when
// available so the VM is threaded through.
type vmCanAssigner interface {
	CanAssignVM(vm *VM, obj Object) (bool, error)
}

// TypeAssignerArray is a list of type assigners (e.g. the allowed types of a
// parameter): ObjectTypes and/or structural types (meti/interface). Named to
// avoid a clash with the existing TypeAssigners walker function.
type TypeAssignerArray []TypeAssigner

// assignByTypeChain implements the ObjectType flavour of AssignTo: obj is
// assignable to `to` when `to` is an ObjectType in the receiver type's ancestry
// chain (the classic IsTypeAssignableTo walk).
func assignByTypeChain(t ObjectType, obj Object, to TypeAssigner) (Object, error) {
	tot, ok := to.(ObjectType)
	if !ok {
		return nil, ErrIncompatibleAssign
	}
	for a := t; a != nil; a = a.Type() {
		if a.Equal(tot) {
			return obj, nil
		}
	}
	return nil, ErrIncompatibleAssign
}

// canAssignByType is the default CanAssign for an ObjectType: obj is assignable
// to the type t when obj's type is assignable to t.
func canAssignByType(t ObjectType, obj Object) (bool, error) {
	return IsTypeAssignableTo(obj.Type(), t), nil
}

// TypeAssignerName returns a display name for a type assigner (an ObjectType's
// Name, a meti/interface's Name, else its ToString).
func TypeAssignerName(t TypeAssigner) string {
	if h, ok := t.(*FuncHeaderObject); ok {
		return h.typeName()
	}
	if n, ok := t.(interface{ Name() string }); ok {
		return n.Name()
	}
	return t.ToString()
}

// TypeAssignerFullName returns a fully-qualified display name for a type
// assigner, falling back to TypeAssignerName.
func TypeAssignerFullName(t TypeAssigner) string {
	if n, ok := t.(interface{ FullName() string }); ok {
		return n.FullName()
	}
	return TypeAssignerName(t)
}

// AssignToType implements the `obj :: to` assign-to-type operator: it returns
// obj when obj is assignable to the type value `to`, otherwise a type error. The
// target may be an ObjectType (plain type assignability) or a structural
// TypeAssigner such as a meti/interface (checked by value, like a parameter
// type). It is the runtime behind OpAssign and chains left-to-right for
// `obj::T1::T2`.
func AssignToType(vm *VM, obj, to Object) (Object, error) {
	if to == TAny {
		return obj, nil
	}
	switch t := to.(type) {
	case vmCanAssigner:
		// structural types (meti/interface) need the VM to resolve signatures.
		if ok, err := t.CanAssignVM(vm, obj); err != nil || ok {
			if err != nil {
				return nil, err
			}
			return obj, nil
		}
	case TypeAssigner:
		// ObjectType (incl. *Class parent-walk) and *Interface.
		if ok, err := t.CanAssign(obj); err != nil || ok {
			if err != nil {
				return nil, err
			}
			return obj, nil
		}
	default:
		return nil, ErrType.NewErrorf("%s is not a type", ReprQuote(to.Type().Name()))
	}
	return nil, incompatibleAssign(vm, obj, to.(TypeAssigner))
}

// mismatchSayer is a type that says why a value is refused (an array type:
// the level not of its size; a contract: what does not fit).
type mismatchSayer interface {
	assignMismatch(vm *VM, obj Object) string
}

// incompatibleAssign is the error of obj refused by to, saying why when to
// can.
func incompatibleAssign(vm *VM, obj Object, to TypeAssigner) error {
	if m, ok := to.(mismatchSayer); ok {
		if why := m.assignMismatch(vm, obj); why != "" {
			return ErrIncompatibleAssign.NewErrorf("%s is not assignable to %s: %s",
				ReprQuote(obj.Type().Name()), ReprQuote(TypeAssignerName(to)), why)
		}
	}
	return ErrIncompatibleAssign.NewErrorf("%s is not assignable to %s",
		ReprQuote(obj.Type().Name()), ReprQuote(TypeAssignerName(to)))
}

// AssignToTypeTransformStrict implements the `obj :> to` transforming cast: into
// a class, an enum value, an interface, a dict or a key-value array only. A
// class or an interface is built from a key/value source (its
// class/enum/interface-typed fields transformed the same way, the others
// checked); an enum takes the member of the value (or of the name); a dict or a
// key-value array is the pairs of the source (`{a: no} :> keyValueArray` is
// `(;a=no)`, `(;a=1) :> dict` is `{a: 1}`). A value already of the target type
// is returned itself, not a copy (`[1, 2] :> array`, `[1, 2] :> []int`); any
// other target is an error that points to `::>` (`[1, 2] :> []str`).
func AssignToTypeTransformStrict(vm *VM, obj, to Object) (Object, error) {
	// a type that makes its values of another (an enum: a member of its name
	// or its value)
	if v, ok, err := transformBy(vm, to, obj); ok || err != nil {
		return v, err
	}
	switch t := to.(type) {
	case *Interface, *Class:
		return AssignToTypeTransform(vm, obj, to)
	case *Contract:
		// the instance of the contract
		return t.Instance(vm, obj, nil)
	}
	// a value already of the type is itself — not a copy: `[1, 2] :> array`,
	// `[1, 2] :> []int`; `[1, 2] :> []str` converts nothing, so it fails
	if ta, ok := to.(TypeAssigner); ok && to != TAny {
		if v, err := AssignToType(vm, obj, ta); err == nil {
			return v, nil
		}
	}
	if t, ok := to.(*BuiltinObjType); ok {
		// the pairs of the source: a dict or a key-value array
		if k := t.TypeKey(); k == TDict || k == TKeyValueArray {
			return vm.CallBuiltin(t.BuiltinType(), nil, obj)
		}
	}
	name := to.Type().Name()
	if ta, ok := to.(TypeAssigner); ok {
		name = TypeAssignerName(ta)
	}
	return nil, ErrIncompatibleAssign.NewErrorf(
		"`:>` transforms only into a class, an enum value, an interface, a dict or a key-value array, not %s: use `::>` to convert",
		ReprQuote(name))
}

// AssignToTypeTransform implements the `obj ::> to` converting cast. For a dict
// cast to an interface it coerces: fields typed by a class/interface are built
// from their nested dicts and a `**name` rest member gathers the interface's
// unnamed keys (see Interface.coerceDict). For every other combination it behaves
// exactly like AssignToType (a checked cast that returns obj unchanged).
func AssignToTypeTransform(vm *VM, obj, to Object) (Object, error) {
	// `expr ::> bool` converts to a boolean by truthiness — the same result as
	// bool(expr), but without the builtin function call (a direct IsFalsy check).
	// Compared by TypeKey (not pointer identity): the `bool` referenced in code and
	// BuiltinObjects[BuiltinBool] can be distinct *BuiltinObjType instances.
	if bt, ok := to.(*BuiltinObjType); ok && bt.TypeKey() == TBool {
		return Bool(!obj.IsFalsy()), nil
	}
	// `typedArray ::> array` converts back to a plain array (a copy of the items).
	if bt, ok := to.(*BuiltinObjType); ok && bt.TypeKey() == TArray {
		if ta, ok := obj.(*TypedArray); ok {
			return ta.Items.Copy(), nil
		}
	}
	switch t := to.(type) {
	case *DictOfType:
		return t.transform(vm, obj)
	case *TypedDictType:
		return t.transform(vm, obj)
	case *KVAOfType:
		return t.transform(vm, obj)
	case *TypedKeyValueArrayType:
		return t.transform(vm, obj)
	}
	// a type that makes its values of another: `"Name" ::> Enum` (or its
	// value) the member — an int or a uint value only, never a float, a
	// decimal or a bool
	if v, ok, err := transformBy(vm, to, obj); ok || err != nil {
		return v, err
	}
	switch t := to.(type) {
	case *Contract:
		// the instance of the contract
		return t.Instance(vm, obj, nil)
	case *TypedArrayType:
		// `arr ::> T` converts an array into a TypedArray of T (each leaf
		// transformed by the element type's own `::>`).
		return t.From(vm, obj)
	case *ArrayType:
		// `[1, 2] ::> []str`, `rows ::> [][2]int`: the sizes checked, each
		// leaf transformed into an element type
		return t.transform(vm, obj)
	case *Interface:
		if t.ArrayDepth > 0 {
			return t.coerceArray(vm, obj, t.ArrayDepth)
		}
		if d, ok := asTransformDict(vm, obj); ok {
			return t.coerceDict(vm, d)
		}
	case *Class:
		// `src :> Class` builds an instance of the target class from the source's
		// members, keeping only the fields the class declares — a conversion between
		// class shapes. An instance already of the class is returned unchanged.
		if _, err := AssignToType(vm, obj, t); err == nil {
			return obj, nil
		}
		if d, ok := asTransformDict(vm, obj); ok {
			return t.coerceFrom(vm, d)
		}
	case *BuiltinObjType:
		// `src ::> T` for a builtin type T (other than bool, handled above) converts
		// by calling T's constructor, so the typed overloads registered with
		// AddMethod apply — `5 ::> str` -> str(5), `"5" ::> int` -> int("5"),
		// `65 ::> char` -> char(65).
		return vm.CallBuiltin(t.BuiltinType(), nil, obj)
	case CallerObject:
		// `src ::> fn` applies a transformer function: it calls fn(src) and returns
		// the result, so any expression can post-process the value inline, e.g.
		// `5 ::> ((v) => v * 10)` -> 50. The transformer always receives src as its
		// single argument, so it is written `(v) => …`. Only a plain callable is a
		// transformer: a type target that also happens to be callable (`any`, a
		// *Class/*BuiltinObjType/*Interface — the latter matched above) is not called
		// with src, so it falls through to the checked-cast behaviour below.
		if _, isType := t.(ObjectType); !isType {
			return vm.Call(t, Args{Array{obj}}, nil)
		}
	}
	return AssignToType(vm, obj, to)
}

// transformCallee reports whether `obj ::> to` is a plain "call to(obj)" transform
// and returns the callable to invoke. Two targets are call-transforms: a builtin
// type other than bool (its constructor converts, honouring AddMethod overloads —
// `5 ::> str` -> str(5)) and a transformer function (`5 ::> ((v) => v*10)`). bool
// (call-free truthiness), any (identity) and the structural coercions (*Interface,
// *Class) are handled in AssignToTypeTransform and are not call-targets. The VM's
// OpAssignTransform handler uses this to invoke the callee through the stack-based
// call path (no argument array allocated), matching a direct call's cost.
func transformCallee(to Object) (CallerObject, bool) {
	switch t := to.(type) {
	case *BuiltinObjType:
		if t.TypeKey() == TBool {
			return nil, false
		}
		return t, true
	case *Interface, *Class:
		return nil, false
	case *ArrayType, *DictOfType, *KVAOfType:
		// a constructor, but `::>` converts each leaf (transform)
		return nil, false
	case ObjectType:
		// any (a *Type) and any other type object: identity/checked cast.
		return nil, false
	case CallerObject:
		return t, true
	}
	return nil, false
}

// typedArrayToArray reports whether `obj ::> to` converts a TypedArray back to a
// plain array (`ta ::> array`): that cast unwraps the items (handled by
// AssignToTypeTransform) instead of calling the `array` constructor, which would
// wrap the typed array as one element.
func typedArrayToArray(obj, to Object) bool {
	if _, ok := obj.(*TypedArray); !ok {
		return false
	}
	bt, ok := to.(*BuiltinObjType)
	return ok && bt.TypeKey() == TArray
}

// asTransformDict materialises obj as a Dict for the `:>` and `::>` transforms. Besides a
// plain Dict it accepts any key/value source that can enumerate its members — a
// KeyValueArray (and any other ToDictConverter) or a class instance — so the
// transform works for "any item getter", not only dict literals. Reports false
// when obj has no enumerable members.
func asTransformDict(vm *VM, obj Object) (Dict, bool) {
	switch v := obj.(type) {
	case Dict:
		return v, true
	case *ClassInstance:
		return v.Fields(), true
	case ToDictConverter:
		return v.ToDict(), true
	}
	return nil, false
}

// assignerAcceptsType reports whether an arg of type t is accepted by the type
// assigner a. For an ObjectType assigner it is plain type assignability; a
// structural assigner (meti/interface) cannot be decided from a type alone in
// the dispatch tree, so it is permissive here — the value-based check happens in
// ParamType.Accept (TypeAssigner.CanAssign).
func assignerAcceptsType(a TypeAssigner, t ObjectType) bool {
	if aot, ok := a.(ObjectType); ok {
		return IsAssignableTo(t, aot)
	}
	return true
}

// ObjectTypeWithTransformBinOperator is implemented by a type that handles the
// transforming casts `:>` and `::>` as the right operand — a value of it made
// of the left one (an enum: its member of a name or a value) —, and so what a
// typed place (a field, a var, a const) is given: ok false when left is not
// one it takes, err saying why (or nil: another may take it).
type ObjectTypeWithTransformBinOperator interface {
	BinOpTransform(vm *VM, left Object) (value Object, ok bool, err error)
}

// transformBy is obj made a value of the type to by to itself
// (ObjectTypeWithTransformBinOperator); ok false when to is not one, or does
// not take obj.
func transformBy(vm *VM, to, obj Object) (Object, bool, error) {
	if t, ok := to.(ObjectTypeWithTransformBinOperator); ok {
		return t.BinOpTransform(vm, obj)
	}
	return nil, false, nil
}

// enumMemberError is the error of obj that is no member of e: a name, an int
// or a uint that names none — or a value of another type, said with its type
// (`2.0` is a float: no member's value, though `2.0 == 2`).
func enumMemberError(obj Object, e *Enum) error {
	switch obj.(type) {
	case Str, Int, Uint, *EnumValue:
		return ErrIncompatibleAssign.NewErrorf("%s is not a member of %s",
			ReprQuote(obj.ToString()), ReprQuote(e.Name()))
	}
	return ErrIncompatibleAssign.NewErrorf("%s %s is not a member of %s: a member is found by its name or its int or uint value",
		ReprQuote(obj.Type().Name()), ReprQuote(obj.ToString()), ReprQuote(e.Name()))
}
