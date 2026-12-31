package gad

import "sort"

var (
	_ Object             = (*Enum)(nil)
	_ ObjectType         = (*Enum)(nil)
	_ ModuleGetter       = (*Enum)(nil)
	_ ModuleSetter       = (*Enum)(nil)
	_ ToDictConverter    = (*Enum)(nil)
	_ IndexSetterUpdater = (*Enum)(nil)
	_ Printabler         = (*Enum)(nil)
	_ ReprTypeNamer      = (*Enum)(nil)
	_ IndexGetter        = (*Enum)(nil)
	_ Iterabler          = (*Enum)(nil)
)

// Enum is an ordered, named set of integer constants produced by the `enum`
// syntax. It is also an ObjectType: each member is an EnumValue whose Type() is
// the owning Enum. An Enum is immutable after construction, indexable by member
// name and iterable in declaration order.
type Enum struct {
	EnumName string
	Values   map[string]*EnumValue
	Module   *ModuleSpec
	// Meta is the enum's `[k=v, …]` metadata (or nil); read as `Enum.@meta`.
	Meta KeyValueArray
	// Parents are the enums it has the members of (`*Parent`), in their order;
	// read as `Enum.@parents`.
	Parents []*Enum
	// Tail is where its numbering ends (EnumTail).
	Tail EnumTail
	// Decl tells an enum of a compiled module from the others: the position of
	// its declaration, 0 for one built otherwise. The bytecode keeps the enum
	// and the parent it is of another the same one by it.
	Decl int
	// order are the members in declaration order.
	order []*EnumValue
}

// NewEnum returns an empty Enum; members are added in order with AddValue.
func NewEnum(enumName string, module *ModuleSpec) *Enum {
	return &Enum{EnumName: enumName, Module: module, Values: make(map[string]*EnumValue, 0)}
}

func (e *Enum) Call(c Call) (Object, error) {
	return nil, ErrNotCallable
}

func (e *Enum) CanCall() bool {
	return false
}

func (e *Enum) Name() string {
	return e.EnumName
}

func (e *Enum) String() string {
	return ReprQuoteTyped(TEnum.name, e.EnumName)
}

func (e *Enum) GadObjectType() {
}

func (e *Enum) AssignTo(_ *VM, obj Object, to TypeAssigner) (Object, error) {
	return assignByTypeChain(e, obj, to)
}

func (e *Enum) CanAssign(obj Object) (bool, error) {
	return canAssignByType(e, obj)
}

// AddValue appends a member with the given name and underlying int/uint value.
// Its Index is the current member count, so members added in source order keep
// that order. A name added again has the new value, in its place.
func (e *Enum) AddValue(name string, value Object) {
	if m := e.Values[name]; m != nil {
		m.Value = value
		return
	}
	m := &EnumValue{
		Enum:  e,
		Index: len(e.order),
		Name:  name,
		Value: value,
	}
	e.Values[name] = m
	e.order = append(e.order, m)
}

func (e *Enum) Iterate(_ *VM, na *NamedArgs) Iterator {
	keys := make([]string, 0, len(e.Values))

	for k := range e.Values {
		keys = append(keys, k)
	}

	sort.Slice(keys, func(i, j int) bool {
		return e.Values[keys[i]].Index < e.Values[keys[j]].Index
	})

	return SliceEntryIteration(TDictIterator, e, keys, func(v string) (_, _ Object, _ error) {
		return Str(v), e.Values[v], nil
	}).ParseNamedArgs(na)
}

// Names returns the member names in declaration (Index) order, matching the
// order of iteration, ToArray and the `@values`/`@pairs` accessors.
// Member is the member of e v names: v a member of e already, its name (a
// str), else its value; false when none is.
// BinOpTransform is the member of the enum left is — its name (`"a4" :> Paper`,
// a typed field given "a4") or its int or uint value —: the enum's
// ObjectTypeWithTransformBinOperator. Not one, ok false and why.
func (e *Enum) BinOpTransform(_ *VM, left Object) (Object, bool, error) {
	if m, ok := e.Member(left); ok {
		return m, true, nil
	}
	return nil, false, enumMemberError(left, e)
}

var _ ObjectTypeWithTransformBinOperator = (*Enum)(nil)

func (e *Enum) Member(v Object) (*EnumValue, bool) {
	switch x := v.(type) {
	case *EnumValue:
		if x.Enum == e {
			return x, true
		}
		return nil, false
	case Str:
		if m, ok := e.Values[string(x)]; ok {
			return m, true
		}
	}
	for _, m := range e.order { // of two with the value, the first
		if m.Value != nil && enumValueIs(m.Value, v) {
			return m, true
		}
	}
	return nil, false
}

// enumValueIs reports whether v is the value of a member: the same number of
// an integer type — a member's value is an int (negative ones too) or a uint,
// and v an int (a negative one finds a negative member, never a uint one) or a
// uint. Nothing else is a member's value: not a float nor a decimal (`2.0 :>
// mode` is no member, though `2.0 == 2`), not a bool.
func enumValueIs(member, v Object) bool {
	switch m := member.(type) {
	case Int:
		switch x := v.(type) {
		case Int:
			return m == x
		case Uint:
			return m >= 0 && uint64(m) == uint64(x)
		}
	case Uint:
		switch x := v.(type) {
		case Uint:
			return m == x
		case Int:
			return x >= 0 && uint64(x) == uint64(m)
		}
	}
	return false
}

func (e *Enum) Names() (ret []string) {
	ret = make([]string, len(e.Values))
	for _, v := range e.Values {
		ret[v.Index] = v.Name
	}
	return
}

// IndexGet resolves a member by name (e.g. `Perm["Read"]`, returning the
// EnumValue) and the following virtual accessors, all in declaration order:
//
//	@names    Array of member names (Str)
//	@members  Array of the members (EnumValue)
//	@values   Array of the underlying int/uint values
//	@dict     Dict of name -> value
//	@pairs    KeyValueArray of {name, value} in declaration order
//	@parents  Array of the enums it has the members of (`*Parent`)
func (e *Enum) IndexGet(vm *VM, index Object) (value Object, err error) {
	key := index.ToString()
	if value, ok := e.Values[key]; ok {
		return value, nil
	}
	names := e.Names()
	switch key {
	case "@name":
		// its name, as declared
		return Str(e.EnumName), nil
	case "@fullName":
		// its name, of its module's: "mod.Kind"
		return Str(e.FullName()), nil
	case "@module":
		// the module that declares it (nil: none, or no VM to read it)
		if vm == nil || e.Module == nil {
			return Nil, nil
		}
		return vm.ModuleFromIndex(e.Module.Index), nil
	case "@items":
		// its members, in their order (each with @name, @value, @index)
		ret := make(Array, len(names))
		for i, name := range names {
			ret[i] = e.Values[name]
		}
		return ret, nil
	case "@names":
		ret := make(Array, len(names))
		for i, name := range names {
			ret[i] = Str(name)
		}
		return ret, nil
	case "@members":
		ret := make(Array, len(names))
		for i, name := range names {
			ret[i] = e.Values[name]
		}
		return ret, nil
	case "@values":
		ret := make(Array, len(names))
		for i, name := range names {
			ret[i] = e.Values[name].Value
		}
		return ret, nil
	case "@dict":
		ret := make(Dict, len(e.Values))
		for name, value := range e.Values {
			ret[name] = value.Value
		}
		return ret, nil
	case "@pairs":
		ret := make(KeyValueArray, len(names))
		for i, name := range names {
			ret[i] = &KeyValue{K: Str(name), V: e.Values[name].Value}
		}
		return ret, nil
	case "@parents":
		ret := make(Array, len(e.Parents))
		for i, p := range e.Parents {
			ret[i] = p
		}
		return ret, nil
	case "@meta":
		return metaObject(e.Meta), nil
	}
	return nil, ErrInvalidIndex.NewError(key)
}

func (e *Enum) ReprTypeName() string {
	return "enum " + ReprQuote(e.FullName())
}

func (e *Enum) Print(state *PrinterState) error {
	defer state.WrapRepr(e)()

	var entries PrintStateDictEntries

	for name, value := range e.Values {
		entries = append(entries, &PrintStateDictEntry{name, value})
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Value.(*EnumValue).Index < entries[j].Value.(*EnumValue).Index
	})

	return state.PrintDict(len(entries),
		func(i int) (Object, error) {
			return Str(entries[i].Name), nil
		}, func(i int) (Object, error) {
			return entries[i].Value, nil
		})
}

// ToArray returns the members as *EnumValue wrappers in declaration order (use
// the `@values` accessor for the underlying int/uint values).
func (e *Enum) ToArray() (arr Array) {
	arr = make(Array, len(e.Values))
	var i int
	for _, v := range e.Values {
		arr[i] = v
		i++
	}
	sort.Slice(arr, func(i, j int) bool {
		return arr[i].(*EnumValue).Index < arr[j].(*EnumValue).Index
	})
	return
}

// UpdateIndexSetter fills out with name -> underlying value entries (not the
// EnumValue wrappers), so ToDict / dict(enum) expose the plain int/uint values.
func (e *Enum) UpdateIndexSetter(out StringIndexSetter) {
	for k, v := range e.Values {
		out.Set(k, v.Value)
	}
}

func (e *Enum) ToDict() (d Dict) {
	d = make(Dict, len(e.Values))
	e.UpdateIndexSetter(d)
	return
}

func (e *Enum) SetModule(m *ModuleSpec) {
	e.Module = m
}

func (e *Enum) GetModule() *ModuleSpec {
	return e.Module
}

func (e *Enum) FullName() string {
	if e.Module != nil {
		return e.Module.Name + "." + e.EnumName
	}
	return e.EnumName
}

func (e *Enum) IsFalsy() bool {
	return len(e.Values) == 0
}

func (e *Enum) Type() ObjectType {
	return TEnum
}

func (e *Enum) ToString() string {
	return ReprQuoteTyped("enum", e.FullName())
}

func (e *Enum) Equal(right Object) bool {
	if o, _ := right.(*Enum); o != nil {
		return o == e
	}
	return false
}

var (
	_ Object      = (*EnumValue)(nil)
	_ IndexGetter = (*EnumValue)(nil)
	_ Printabler  = (*EnumValue)(nil)
)

// EnumValue is a single member of an Enum: its declaration Index, owning Enum,
// Name and the underlying Int/Uint Value. Its members are reachable from Gad as
// `.name`, `.value`, `.index` and `.enum`.
type EnumValue struct {
	Index int
	Enum  *Enum
	Name  string
	Value Object
	// Meta is the item's `[k=v, …]` metadata (or nil); read as `Enum.Item.@meta`.
	Meta KeyValueArray
}

func (e *EnumValue) IsFalsy() bool {
	return e.Value.IsFalsy()
}

func (e *EnumValue) Type() ObjectType {
	return e.Enum
}

func (e *EnumValue) IsInt() (ok bool) {
	_, ok = e.Value.(Int)
	return
}

// ToString returns the string of the member's underlying Value, so an enum
// member stringifies (str(), printing, interpolation) as its value.
func (e *EnumValue) ToString() string {
	return e.Value.ToString()
}

// Print writes the member: its value as its text (str/print); as gad code
// writes it as its literal, inside a collection (`Color.red`,
// `gad.SortOrder.desc`); in repr mode, in detail —
// `‹enum ‹FullName›: red = ‹uint: 1u››`.
func (e *EnumValue) Print(s *PrinterState) error {
	if !s.IsRepr {
		if s.IsLiteral() {
			return s.WriteString(e.Code())
		}
		return s.Print(e.Value)
	}
	defer s.WrapReprString("enum " + ReprQuote(e.Enum.FullName()))()
	s.WriteString(e.Name + " = ")
	return s.Print(e.Value)
}

// Code is the member as gad code writes it: `Color.red`, a builtin enum's
// with its namespace (`gad.SortOrder.desc`).
func (e *EnumValue) Code() string {
	name := e.Enum.EnumName
	if e.Enum.Module == gadModuleSpec {
		name = "gad." + name
	}
	return name + "." + e.Name
}

func (e *EnumValue) Equal(right Object) bool {
	if rv, _ := right.(*EnumValue); rv != nil {
		return rv == e
	}
	return false
}

// IndexGet exposes the value's members: `name` (the field name), `value` (the
// underlying int/uint), `index` (declaration order) and `enum` (the owning
// Enum).
func (e *EnumValue) IndexGet(_ *VM, index Object) (Object, error) {
	// the reflect keys (@name, …) as the enum's and a class's are; the
	// plain ones too, as they were
	switch index.ToString() {
	case "name", "@name":
		return Str(e.Name), nil
	case "value", "@value":
		return e.Value, nil
	case "index", "@index":
		return Int(e.Index), nil
	case "enum", "@enum":
		return e.Enum, nil
	case "@meta":
		return metaObject(e.Meta), nil
	}
	return nil, ErrInvalidIndex.NewError(index.ToString())
}
