package gad

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/gad-lang/gad/repr"
	"github.com/gad-lang/gad/token"
	"github.com/gad-lang/gad/utils"
)

// ClassParent is one entry in a class's inheritance list: a parent Class and the
// Alias under which its members are reachable (defaults to the parent's name).
type ClassParent struct {
	Alias string
	Type  *Class
}

// FieldTypes are the declared types a class field accepts. Each is a TypeAssigner
// — a plain ObjectType (int, str, a class, …) or a structural type such as an
// interface — so a field may be typed by an interface it must satisfy, matching
// what a function parameter accepts. An empty list means the field is untyped.
type FieldTypes []TypeAssigner

// String renders the accepted types as `A|B|C` (their type-assigner names).
func (t FieldTypes) String() string {
	s := make([]string, len(t))
	for i, ta := range t {
		s[i] = TypeAssignerName(ta)
	}
	return strings.Join(s, "|")
}

// ClassField is a declared field of a Class: its Name, optional accepted Types,
// positional index within the instance, and default Value (an initialiser or nil
// when the field has no default).
type ClassField struct {
	class *Class
	Name  string
	Types FieldTypes
	index int
	Value Object
	// Nullable marks the field as also accepting nil, written `name? T` (`x? int`).
	Nullable bool
	// Meta is the field's `[k=v, …]` metadata (or nil); read as `Class.field.@meta`.
	Meta KeyValueArray
}

// MetaOverride is the metadata of a field declared again over a parent's
// (`*P`) that the parent sees: `[override] page Page = new(; …)` — set on the
// class's instance, set on its parents' that declare it (a method of a parent
// reads it), each by its own type. Without it the parent keeps its own field.
const MetaOverride = "override"

// IsOverride says the field is `[override]`.
func (f *ClassField) IsOverride() bool {
	for _, kv := range f.Meta {
		if kv.K.ToString() == MetaOverride {
			return kv.V == nil || !kv.V.IsFalsy()
		}
	}
	return false
}

func (f *ClassField) IsFalsy() bool {
	return false
}

func (f *ClassField) Type() ObjectType {
	return TClassField
}

// IndexGet implements the field reflection keys `@name`, `@meta`, `@types`
// (the types it accepts: a group's, its class) and `@nullable`.
func (f *ClassField) IndexGet(_ *VM, index Object) (Object, error) {
	switch index.ToString() {
	case "@name":
		return Str(f.Name), nil
	case "@meta":
		return metaObject(f.Meta), nil
	case "@types":
		types := make(Array, len(f.Types))
		for i, t := range f.Types {
			types[i] = t
		}
		return types, nil
	case "@nullable":
		return Bool(f.Nullable), nil
	}
	return nil, ErrInvalidIndex.NewError(index.ToString())
}

func (f *ClassField) String() string {
	return string(MustToStr(nil, f))
}

func (f *ClassField) ToString() string {
	return f.String()
}

func (f *ClassField) ReprTypeName() string {
	return "class field " + ReprQuote(f.Name) + " of " + ReprQuote(f.class.FullName())
}

func (f *ClassField) Print(state *PrinterState) (err error) {
	defer state.WrapRepr(f)()

	if len(f.Types) > 0 {
		state.WriteString(f.Types.String())
	} else {
		state.WriteString(TAny.name)
	}
	if f.Value != nil {
		state.WriteString(" = ")
		return state.Print(f.Value)
	}
	return
}

func (f *ClassField) Equal(right Object) bool {
	if r, _ := right.(*ClassField); r != nil {
		return r.class == f.class && r.Name == f.Name
	}
	return false
}

type ClasPropertySetter struct {
	class      *Class
	Handler    CallerObject
	ValueTypes ObjectTypes
}

func (s *ClasPropertySetter) ToParamTypes() (t ParamsTypes) {
	return ParamsTypes{
		ObjectTypes{s.class},
		s.ValueTypes,
	}
}

type ClassGoMethodHandler struct {
	Handler    CallerObject
	ParamTypes ParamsTypes
}

type ClassGoMethod struct {
	Name     string
	Handlers []*ClassGoMethodHandler
}

var (
	_ Object       = (*ClassProperty)(nil)
	_ MethodAdder  = (*ClassProperty)(nil)
	_ MethodCaller = (*ClassProperty)(nil)
)

// ClassProperty is a computed property of a Class (declared with `prop`): a
// named getter/setter backed by a FuncSpec, whose overloads distinguish the
// zero-arg getter `(this)` from the typed setters `(this, value)`.
type ClassProperty struct {
	class *Class
	name  string
	f     *FuncSpec
}

// NewClassProperty returns an empty property named name on class, ready for
// getter/setter overloads to be added to its FuncSpec.
func NewClassProperty(class *Class, name string) *ClassProperty {
	p := &ClassProperty{class: class, name: name}
	p.f = NewFuncSpec(p)
	return p
}

func (p *ClassProperty) FullName() string {
	return p.class.FullName() + "#" + p.name
}

func (p *ClassProperty) GetModule() *ModuleSpec {
	return nil
}

func (p *ClassProperty) FuncSpecName() string {
	return "class property " + repr.Quote(p.FullName())
}

func (p *ClassProperty) ToString() string {
	return p.String()
}

func (p *ClassProperty) String() string {
	return string(MustToStr(nil, p))
}

func (p *ClassProperty) Print(state *PrinterState) (err error) {
	if !state.IsRepr {
		return state.WriteString(fmt.Sprintf("class property %s of %s", repr.Quote(p.FullName()), p.class.FullName()))
	}
	return p.f.PrintFuncWrapper(state, p)
}

func (p *ClassProperty) AddMethodByTypes(vm *VM, argTypes ParamsTypes, handler CallerObject, override bool, onAdd func(method *TypedCallerMethod) error) error {
	switch len(argTypes) {
	case 1:
		return p.AddGetter(handler, argTypes[0], override, onAdd)
	case 2:
		return p.AddSetter(handler, argTypes[0], argTypes[1], override, onAdd)
	default:
		return ErrClassPropertyChange.NewErrorf("Getter or Setter of property %s requires 1 and 2 parameters", p.FullName())
	}
}

// A ClassProperty dispatches through its getter/setter FuncSpec, so it is a
// MethodCaller: the accessors below delegate to `p.f`. This lets
// `met ~Class.prop($old, …)` and `gad.methodFromArgs(Class.prop, …)` resolve a
// getter/setter overload the same way function methods are resolved.

// GetFuncSpec exposes the property's getter/setter dispatcher so helpers such as
// gad.methodFromArgs can resolve a registered accessor by argument types.
func (p *ClassProperty) GetFuncSpec() *FuncSpec { return p.f }

// Call dispatches to the matching getter or setter.
func (p *ClassProperty) Call(c Call) (Object, error) { return p.f.Call(c) }

// CallerMethods returns the getter/setter method tree.
func (p *ClassProperty) CallerMethods() *MethodArgType { return p.f.CallerMethods() }

// CallerMethodWithValidationCheckOfArgs resolves an accessor from args.
func (p *ClassProperty) CallerMethodWithValidationCheckOfArgs(args Args) (CallerObject, bool) {
	return p.f.CallerMethodWithValidationCheckOfArgs(args)
}

// CallerMethodWithValidationCheckOfArgsTypes resolves an accessor from argument
// types.
func (p *ClassProperty) CallerMethodWithValidationCheckOfArgsTypes(types ObjectTypeArray) (CallerObject, bool) {
	return p.f.CallerMethodWithValidationCheckOfArgsTypes(types)
}

// CallerMethodOfArgsTypes resolves an accessor from argument types.
func (p *ClassProperty) CallerMethodOfArgsTypes(types ObjectTypeArray) CallerObject {
	return p.f.CallerMethodOfArgsTypes(types)
}

// HasCallerMethods reports whether any getter/setter is registered.
func (p *ClassProperty) HasCallerMethods() bool { return p.f.HasCallerMethods() }

// CallerMethodDefault returns the accessor default caller, if any.
func (p *ClassProperty) CallerMethodDefault() CallerObject { return p.f.CallerMethodDefault() }

// accessors reports which accessor overloads the property has: a getter is a
// one-parameter overload (just `this`), a setter a two-parameter one (`this,
// value`). Used to mirror the property into an interface member (get/set/prop).
func (p *ClassProperty) accessors() (hasGetter, hasSetter bool) {
	p.f.Methods.Walk(func(m *TypedCallerMethod) any {
		switch len(m.types) {
		case 1:
			hasGetter = true
		case 2:
			hasSetter = true
		}
		return nil
	})
	return
}

func (p *ClassProperty) IsFalsy() bool {
	return p.f.IsFalsy()
}

func (p *ClassProperty) Type() ObjectType {
	return TClassProperty
}

// IndexGet implements the property reflection keys via its FuncSpec (`@name`,
// `@meta`, `@methods`, `@args`, `@nargs`, `@ret`).
func (p *ClassProperty) IndexGet(vm *VM, index Object) (Object, error) {
	if v, ok, err := p.f.reflectIndex(vm, p.name, index); ok {
		return v, err
	}
	return nil, ErrInvalidIndex.NewError(index.ToString())
}

func (p *ClassProperty) Equal(right Object) bool {
	if ot, ok := right.(*ClassProperty); ok && ot == p {
		return true
	}
	return false
}

func (p ClassProperty) Clone() *ClassProperty {
	cp := &p
	cp.f = cp.f.CopyWithTarget(cp)
	return &p
}

func (p *ClassProperty) Name() string {
	return p.name
}

func (p *ClassProperty) Add(handler CallerObject, argTypes ParamsTypes) (err error) {
	return p.AddMethodByTypes(nil, argTypes, handler, false, nil)
}

func (p *ClassProperty) AddGetter(v Object, thisType ParamTypes, override bool, onAdd func(method *TypedCallerMethod) error) (err error) {
	if IsFunction(v) {
		v := v.(CallerObject)
		err = p.f.Methods.Add(ParamsTypes{thisType}, NewCallerMethod(p.class, v), override, onAdd)
	} else {
		err = ErrClassPropertyChange.NewErrorf("Getter of property %s is not a raw caller object", ReprQuote(p.FullName()))
	}
	return
}

func (p *ClassProperty) AddSetter(v Object, thisType, valueType ParamTypes, override bool, onAdd func(method *TypedCallerMethod) error) (err error) {
	if IsFunction(v) {
		v := v.(CallerObject)
		err = p.f.Methods.Add(ParamsTypes{thisType, valueType}, NewCallerMethod(p.class, v), override, onAdd)
	} else {
		err = ErrClassPropertyChange.NewErrorf("Setter of property %s is not a raw caller object", ReprQuote(p.FullName()))
	}
	return
}

func (p *ClassProperty) VMAdd(vm *VM, v Object) error {
	return SplitCaller(vm, v, func(co CallerObject, types ParamsTypes) error {
		return p.Add(co, types)
	})
}

func (p *ClassProperty) ReprTypeName() string {
	return "class property " + ReprQuote(p.Name()) + " of " + ReprQuote(p.class.FullName())
}

func (p *ClassProperty) NewGetter(this *ClassInstance) *ClassInstancePropertyGetter {
	co := p.f.Methods.GetMethod(ObjectTypeArray{this.class})
	if co == nil {
		return nil
	}
	return &ClassInstancePropertyGetter{
		this: this,
		p:    p,
		h:    co,
	}
}

func (p *ClassProperty) NewSetter(vm *VM, this *ClassInstance) *ClassInstancePropertySetter {
	s := &ClassInstancePropertySetter{
		p:    p,
		this: this,
		vm:   vm,
	}
	return s
}

var (
	_ Object       = (*ClassConstructor)(nil)
	_ MethodAdder  = (*ClassConstructor)(nil)
	_ CallerObject = (*ClassConstructor)(nil)
)

// ClassConstructor is a Class's constructor: a callable FuncSpec holding the
// user `new` handler overloads plus the default handler (Class.Construct). It is
// invoked when a Class is called to build an instance.
type ClassConstructor struct {
	class *Class
	f     *FuncSpec
}

func (c *ClassConstructor) Call(c2 Call) (Object, error) {
	return c.f.Call(c2)
}

func (c *ClassConstructor) Name() string {
	return "classConstructor"
}

func (c *ClassConstructor) FullName() string {
	return c.class.FullName() + "#" + c.Name()
}

func (c *ClassConstructor) AddMethodByTypes(vm *VM, argTypes ParamsTypes, handler CallerObject, override bool, onAdd func(method *TypedCallerMethod) error) error {
	if len(argTypes) < 1 {
		return ErrClassMethodRegister.NewErrorf("Method %s for %s requires minimum 1 parameter for Class value", ReprQuote(handler.Name()), ReprQuote(c.FullName()))
	}
	return c.f.AddMethodByTypes(vm, argTypes, handler, override, onAdd)
}

// GetFuncSpec exposes the constructor's dispatcher so helpers such as
// gad.methodFromArgs can resolve a registered constructor by argument types.
func (c *ClassConstructor) GetFuncSpec() *FuncSpec { return c.f }

func (c *ClassConstructor) IsFalsy() bool {
	return c.f.IsFalsy()
}

func (c *ClassConstructor) Type() ObjectType {
	return TClassConstructor
}

func (c *ClassConstructor) Print(state *PrinterState) (err error) {
	return c.f.PrintFuncWrapper(state, c)
}

func (c *ClassConstructor) GetModule() *ModuleSpec {
	return nil
}

func (c *ClassConstructor) FuncSpecName() string {
	return "class constructor of " + ReprQuote(c.class.FullName())
}

func (c *ClassConstructor) ToString() string {
	return c.String()
}

func (c *ClassConstructor) String() string {
	return string(MustToStr(nil, c))
}

func (c *ClassConstructor) Equal(right Object) bool {
	return right == c
}

var (
	_ Object       = (*ClassMethod)(nil)
	_ MethodAdder  = (*ClassMethod)(nil)
	_ CallerObject = (*ClassMethod)(nil)
)

// ClassMethod is a named method of a Class: a callable FuncSpec that may carry
// several typed overloads. On an instance it is bound as a ClassInstanceMethod
// (with `this` prepended).
type ClassMethod struct {
	class *Class
	f     *FuncSpec
	name  string
}

func (m *ClassMethod) IsFalsy() bool {
	return false
}

func (m *ClassMethod) ReprTypeName() string {
	return "class method " + ReprQuote(m.Name()) + " of " + ReprQuote(m.class.FullName())
}

func NewClassMethod(name string, class *Class) *ClassMethod {
	m := &ClassMethod{class: class, name: name}
	m.f = NewFuncSpec(m)
	return m
}

func (m *ClassMethod) NewInstance(this *ClassInstance) *ClassInstanceMethod {
	return &ClassInstanceMethod{
		this:   this,
		method: m,
	}
}

func (m *ClassMethod) Call(c Call) (Object, error) {
	return m.f.Call(c)
}

func (m *ClassMethod) Name() string {
	return m.name
}

func (m *ClassMethod) FullName() string {
	return m.class.FullName() + "#" + m.Name()
}

func (m *ClassMethod) Equal(right Object) bool {
	if r, _ := right.(*ClassMethod); r == m {
		return true
	}
	return false
}

func (m *ClassMethod) AddMethodByTypes(vm *VM, argTypes ParamsTypes, handler CallerObject, override bool, onAdd func(method *TypedCallerMethod) error) error {
	if len(argTypes) < 1 {
		return ErrClassMethodRegister.NewErrorf("Method %s for %s requires minimum 1 parameter for instance value", handler.ToString(), ReprQuote(m.FullName()))
	}
	return m.f.AddMethodByTypes(vm, argTypes, handler, override, onAdd)
}

// GetFuncSpec exposes the method's dispatcher so helpers such as
// gad.methodFromArgs can resolve a registered method by argument types.
func (m *ClassMethod) GetFuncSpec() *FuncSpec { return m.f }

func (m *ClassMethod) Type() ObjectType {
	return TClassMethod
}

// IndexGet implements the method reflection keys via its FuncSpec (`@name`,
// `@meta`, `@methods`, `@args`, `@nargs`, `@ret`).
func (m *ClassMethod) IndexGet(vm *VM, index Object) (Object, error) {
	if v, ok, err := m.f.reflectIndex(vm, m.name, index); ok {
		return v, err
	}
	return nil, ErrInvalidIndex.NewError(index.ToString())
}

func (m *ClassMethod) FuncSpecName() string {
	return "class method " + ReprQuote(m.FullName())
}

func (m *ClassMethod) ToString() string {
	return m.String()
}

func (m *ClassMethod) String() string {
	return string(MustToStr(nil, m))
}

func (m *ClassMethod) Print(state *PrinterState) (err error) {
	return m.f.PrintFuncWrapper(state, m)
}

var (
	_ Object           = (*Class)(nil)
	_ IndexGetter      = (*Class)(nil)
	_ CallerObject     = (*Class)(nil)
	_ NameCallerObject = (*Class)(nil)
	_ Printabler       = (*Class)(nil)
	_ MethodAdder      = (*Class)(nil)
)

// Class is a user-defined type created with the `Class(name; …)` builtin. It is
// an ObjectType (so values can be type-checked against it) and is itself
// callable: calling a Class constructs a ClassInstance via its constructor.
//
// A class owns its fields (with defaults), methods, getter/setter properties and
// new-handlers, plus a list of parent classes for inheritance. It is assembled
// by NewClass followed by Define (which reads the `fields`/`methods`/
// `properties`/`new`/`extends` named args); members can also be added
// incrementally via AddField/AddMethod/AddProperty and the `met`/`prop` syntax.
type Class struct {
	new           *ClassConstructor         // the constructor (new-handlers + default)
	name          string                    // type name
	module        *ModuleSpec               // defining module (qualifies FullName)
	parents       []*ClassParent            // parent classes (with aliases) for inheritance
	fieldsMap     map[string]*ClassField    // declared fields, by name
	propertiesMap map[string]*ClassProperty // getter/setter properties, by name
	methodsMap    map[string]*ClassMethod   // methods, by name
	// initFields is a single no-argument callable that computes the defaults of
	// every field whose default is a non-literal expression that is not a `(= …)`
	// ComputedExpr (those are stored per field). It runs once per construction and
	// returns a key-value array of {fieldName: value}, so several such fields are
	// initialised with ONE call. Set from the `initFields=` arg of Class.Define.
	initFields CallerObject
	// mixins are the mixins the class pulls in with `use A, B` (its `@mixins`), in
	// declaration order. mixinsFlat is the deduplicated flattening of each mixin's
	// lineage (parent mixins before the mixin, first occurrence wins); their
	// members are merged into the class and their initFields run at construction.
	mixins     []*Mixin
	mixinsFlat []*Mixin
	// Meta is the class's `[k=v, …]` metadata (or nil); read as `Class.@meta`.
	Meta KeyValueArray
	// OrderedFields makes its instances give their fields in the order the
	// class declares them — keys, values, items, printing (as `@flat`) —;
	// else a dict's order, none. A class is ordered (NewClass): an
	// application may turn it off.
	OrderedFields bool
	// order is an `[ordered]` class's body as it declares it — "f:<field>",
	// "p:<parent>", "u:<mixin>", "s:<spread>", a parent, a mixin, a spread by
	// its index —: what `@flat` lists its fields by. mixinFields and
	// spreadFields are the fields each mixin of its `use` and each `**Expr`
	// added, in order.
	order        []string
	mixinFields  [][]string
	spreadFields [][]string
	// TParams are a generic's instance's type parameters, each and the type
	// it is there (an array of them, a union), read as `Class.@tparams`; nil
	// for a class that is not generic.
	TParams KeyValueArray
}

// NewClass returns an empty Class with the given name and defining module, its
// constructor wired to Construct. Members are added afterwards via Define or the
// AddField/AddMethod/AddProperty helpers.
func NewClass(name string, module *ModuleSpec) (t *Class) {
	t = &Class{
		OrderedFields: true,
		module:        module,
		name:          name,
		fieldsMap:     make(map[string]*ClassField),
		propertiesMap: make(map[string]*ClassProperty),
		methodsMap:    make(map[string]*ClassMethod),
		new:           &ClassConstructor{},
	}

	t.new.class = t
	t.new.f = NewFuncSpec(t.new)
	// The default constructor takes the ClassInitiator (`new`) as its single
	// positional param and initialises its instance from the call's named args.
	t.new.f.defaul = &Function{
		FuncName: ReprQuote("new"),
		Value:    t.constructDefault,
		Header: NewFunctionHeader().WithParams(func(newParam func(name string) *ParamBuilder) {
			newParam("new")
		}),
	}
	return
}

func (Class) GadObjectType() {}

func (t *Class) AssignTo(_ *VM, obj Object, to TypeAssigner) (Object, error) {
	if dst, _ := to.(*Class); dst != nil {
		if ok, _ := dst.CanAssign(obj); ok {
			return obj, nil
		}
	}
	return nil, ErrIncompatibleAssign
}

func (t *Class) CanAssign(obj Object) (ok bool, err error) {
	if cls, _ := obj.Type().(*Class); cls != nil {
		if cls == t {
			return true, nil
		}
		cls.Walk(func(parent *Class) (mode utils.WalkMode) {
			if t == parent {
				ok = true
				return utils.WalkModeBreak
			}
			return utils.WalkModeContinue
		})
	}
	return
}

func (t *Class) Walk(cb func(parent *Class) (mode utils.WalkMode)) {
	utils.SingleWalk(t,
		func(e *Class, cb func(*Class) utils.WalkMode) bool {
			var mode utils.WalkMode
			for _, p := range e.parents {
				mode = cb(p.Type)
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

func (t *Class) Name() string {
	return t.name
}

// A Class dispatches calls through its constructor, so it is a MethodCaller: the
// method-resolution accessors delegate to the constructor's FuncSpec
// (`Class.new.f`). This lets `met ~Name($old, …)` and `gad.methodFromArgs(Name,
// …)` resolve constructor overloads the same way they resolve function methods.

// GetFuncSpec exposes the constructor's dispatcher.
func (t *Class) GetFuncSpec() *FuncSpec { return t.new.f }

// CallerMethods returns the constructor's method tree.
func (t *Class) CallerMethods() *MethodArgType { return t.new.f.CallerMethods() }

// CallerMethodWithValidationCheckOfArgs resolves a constructor method from args.
func (t *Class) CallerMethodWithValidationCheckOfArgs(args Args) (CallerObject, bool) {
	return t.new.f.CallerMethodWithValidationCheckOfArgs(args)
}

// CallerMethodWithValidationCheckOfArgsTypes resolves a constructor method from
// argument types.
func (t *Class) CallerMethodWithValidationCheckOfArgsTypes(types ObjectTypeArray) (CallerObject, bool) {
	return t.new.f.CallerMethodWithValidationCheckOfArgsTypes(types)
}

// CallerMethodOfArgsTypes resolves a constructor method from argument types.
func (t *Class) CallerMethodOfArgsTypes(types ObjectTypeArray) CallerObject {
	return t.new.f.CallerMethodOfArgsTypes(types)
}

// HasCallerMethods reports whether the constructor has registered methods.
func (t *Class) HasCallerMethods() bool { return t.new.f.HasCallerMethods() }

// CallerMethodDefault returns the constructor's default caller, if any.
func (t *Class) CallerMethodDefault() CallerObject { return t.new.f.CallerMethodDefault() }

func (t *Class) FullName() string {
	if t.module == nil {
		return t.name
	}
	return t.module.Name + "." + t.name
}

func (t *Class) Type() ObjectType {
	return TClass
}

func (t *Class) Module() *ModuleSpec {
	return t.module
}

// Define populates the class from the call's named args: `new` (constructor
// handler(s)), `fields` (a KeyValueArray of field specs), `methods`,
// `properties` and `extends` (parent classes). Each recognised arg runs its
// corresponding CallAdd* helper. Unrecognised named args are rejected
// (ErrUnexpectedNamedArg), so callers that handle some args themselves must
// consume those first (see NewClassFunc / NamedArgs.GetDoCheck).
func (t *Class) Define(c Call) (err error) {
	var (
		dictTA = TypeAssertionFromTypes(TDict)

		fields = &NamedArgVar{
			Name:          "fields",
			TypeAssertion: TypeAssertionFromTypes(TKeyValueArray, TDict),
			Do: func(value Object) error {
				return t.CallAddFields(Call{VM: c.VM, Args: Args{Array{value}}})
			},
		}

		methods = &NamedArgVar{
			Name:          "methods",
			TypeAssertion: TypeAssertionFromTypes(TDict, TKeyValueArray, TArray),
			Do: func(value Object) (err error) {
				return t.CallAddMethods(Call{VM: c.VM, Args: Args{Array{value}}})
			},
		}

		properties = &NamedArgVar{
			Name:          "props",
			TypeAssertion: dictTA,
			Do: func(value Object) (err error) {
				return t.CallAddProperties(Call{VM: c.VM, Args: Args{Array{value}}})
			},
		}

		constructor = &NamedArgVar{
			Name:          "new",
			TypeAssertion: NewTypeAssertion(TypeAssertions(WithCallable(), WithArray())),
			Do: func(value Object) (err error) {
				return t.CallAddNewHandlers(Call{VM: c.VM, Args: Args{Array{value}}})
			},
		}

		extends = &NamedArgVar{
			Name:          "extends",
			TypeAssertion: TypeAssertionFromTypes(TArray),
			// The extends array lists the parent classes; each element is a
			// parent spec (a class, an `[alias=class]` pair or an array of specs —
			// see CallExtends). Spread the elements so each is handled on its own.
			Do: func(value Object) (err error) {
				return t.CallExtends(Call{VM: c.VM, Args: Args{value.(Array)}})
			},
		}

		initFields = &NamedArgVar{
			Name:          "initFields",
			TypeAssertion: NewTypeAssertion(TypeAssertions(WithCallable())),
			// A single no-arg callable returning a key-value array of the
			// non-literal, non-ComputedExpr field defaults; run once per
			// construction (see Class.initFields and ClassInstance.Init).
			Do: func(value Object) error {
				t.initFields, _ = value.(CallerObject)
				return nil
			},
		}

		mixins = &NamedArgVar{
			Name:          "mixins",
			TypeAssertion: TypeAssertionFromTypes(TArray),
			// The mixins pulled in via `use A, B`. Processed before `fields` so the
			// mixin fields take the lowest indices and are initialised first (see
			// ClassInstance.Init).
			Do: func(value Object) error {
				return t.useMixins(c.VM, value.(Array))
			},
		}

		meta = &NamedArgVar{
			Name:          "meta",
			TypeAssertion: TypeAssertionFromTypes(TKeyValueArray),
			// The class's `[k=v, …]` metadata, read as `Class.@meta`.
			Do: func(value Object) error {
				t.Meta, _ = value.(KeyValueArray)
				if v := t.Meta.Get(Str("ordered")); v != nil && !v.IsFalsy() {
					t.OrderedFields = true
				}
				return nil
			},
		}

		tparams = &NamedArgVar{
			Name:          "tparams",
			TypeAssertion: TypeAssertionFromTypes(TKeyValueArray),
			// A generic's instance's type parameters, read as `Class.@tparams`.
			Do: func(value Object) error {
				t.TParams, _ = value.(KeyValueArray)
				return nil
			},
		}

		// spread are the `**Expr` body items: each a dict (or key-value array)
		// of fields, methods and props, added after the declared members.
		spread = &NamedArgVar{
			Name:          "spread",
			TypeAssertion: TypeAssertionFromTypes(TArray),
			Do: func(value Object) error {
				for _, item := range value.(Array) {
					n := len(t.fieldsMap)
					if err := t.addSpread(c.VM, item); err != nil {
						return err
					}
					t.spreadFields = append(t.spreadFields, t.fieldNamesFrom(n))
				}
				return nil
			},
		}

		// order is an `[ordered]` class's body as written (the compiler's
		// classOrderExpr): what `@flat` lists its fields by.
		order = &NamedArgVar{
			Name:          "order",
			TypeAssertion: TypeAssertionFromTypes(TArray),
			Do: func(value Object) error {
				for _, it := range value.(Array) {
					t.order = append(t.order, it.ToString())
				}
				t.OrderedFields = true
				return nil
			},
		}
	)

	if err = c.NamedArgs.GetDo(meta, tparams, mixins, constructor, fields, methods, properties, extends, initFields, spread, order); err != nil {
		return
	}
	// With every member registered, validate the class against the contract each
	// used mixin requires (`class :: mixin.@classInterface`: the mixin's `this`
	// block and its parents). This runs once here so a mixin's methods can rely on
	// their `this` without a per-call check.
	return t.validateMixinContracts(c.VM)
}

// validateMixinContracts checks that the class declares every member required by
// each used mixin's `@classInterface` (its `this`-block requirements and parent
// contracts). It runs after all members are registered (own + merged mixin), so a
// requirement satisfied by an own method is seen. Returns ErrDefineClass naming
// the mixin and the first missing member, or the mixin's own contract error (a
// member name shared by two different extended interfaces — see
// interfaceRequiredNames).
func (t *Class) validateMixinContracts(vm *VM) error {
	for _, m := range t.mixinsFlat {
		req, err := interfaceRequiredNames(vm, m.ClassInterface())
		if err != nil {
			return err // already an ErrDefineClass; names the conflicting interfaces
		}
		for _, name := range sortedKeys(req) {
			if !t.declaresMember(name) {
				return ErrDefineClass.NewErrorf(
					"class %q does not satisfy mixin %q: missing %q (required by its `this` interface)",
					t.name, m.name, name)
			}
		}
	}
	return nil
}

// declaresMember reports whether the class (or a transitive parent) declares a
// member of the given name — a field, property or method.
func (t *Class) declaresMember(name string) bool {
	if _, ok := t.fieldsMap[name]; ok {
		return true
	}
	if _, ok := t.propertiesMap[name]; ok {
		return true
	}
	if _, ok := t.methodsMap[name]; ok {
		return true
	}
	for _, p := range t.parents {
		if p.Type.declaresMember(name) {
			return true
		}
	}
	return false
}

// interfaceRequiredNames returns the set of member names an interface requires,
// flattened across its extends graph via Interface.Simplify (`@simplify`) — which
// dedups by interface and rejects a member name shared by two different
// interfaces (see Interface.Simplify).
func interfaceRequiredNames(vm *VM, root *Interface) (map[string]bool, error) {
	simple, err := root.Flatten(vm)
	if err != nil {
		return nil, err
	}
	names := make(map[string]bool, len(simple.Fields)+len(simple.Props)+len(simple.Methods))
	for _, f := range simple.Fields {
		names[f.Name] = true
	}
	for _, p := range simple.Props {
		names[p.Name] = true
	}
	for _, m := range simple.Methods {
		names[m.Name] = true
	}
	return names, nil
}

func (t *Class) String() string {
	return TypeToString("class " + t.name)
}

func (t *Class) Extends(parent *Class, alias string) *Class {
	if alias == "" {
		alias = parent.name
	}
	t.parents = append(t.parents, &ClassParent{Type: parent, Alias: alias})
	return t
}

func (t *Class) AddMethod(name string) (_ *ClassMethod, err error) {
	if _, ok := t.methodsMap[name]; ok {
		return nil, ErrDefineClass.NewError(fmt.Sprintf("Duplicate method %q", name))
	}

	m := NewClassMethod(name, t)
	t.methodsMap[name] = m
	return m, nil
}

// AddGoMethod adds the method name, fn in Go: called with the instance
// (`this`) first, then the call's arguments.
func (t *Class) AddGoMethod(name string, fn func(c Call) (Object, error)) error {
	m, err := t.AddMethod(name)
	if err != nil {
		return err
	}
	m.f.defaul = &Function{FuncName: name, Value: fn}
	return nil
}

func (t *Class) Constructor() *ClassConstructor {
	return t.new
}

func (t *Class) AddField(field ...*ClassField) error {
	for _, field := range field {
		if _, ok := t.fieldsMap[field.Name]; ok {
			return ErrDefineClass.NewErrorf("duplicate field %q", field.Name)
		}

		t.fieldsMap[field.Name] = &ClassField{
			class:    t,
			Name:     field.Name,
			Types:    field.Types,
			Value:    field.Value,
			index:    len(t.fieldsMap),
			Nullable: field.Nullable,
			Meta:     field.Meta,
		}
	}
	return nil
}

// DeclaresField reports whether the class or one of its (transitive) parents
// declares a field named name.
func (t *Class) DeclaresField(name string) bool {
	if _, ok := t.fieldsMap[name]; ok {
		return true
	}
	for _, p := range t.parents {
		if p.Type.DeclaresField(name) {
			return true
		}
	}
	return false
}

// parentDeclaringField returns the first parent whose subtree declares a field
// named name, or nil. Used to route a promoted (anonymous-field) value to the
// embedded parent instance that owns it.
func (t *Class) parentDeclaringField(name string) *ClassParent {
	for _, p := range t.parents {
		if p.Type.DeclaresField(name) {
			return p
		}
	}
	return nil
}

func (t *Class) AddProperty(name string, f *Func) (err error) {
	if _, ok := t.propertiesMap[name]; ok {
		return ErrClassPropertyRegister.NewErrorf("property %s already exists", name)
	}

	p := NewClassProperty(t, name)

	if err, _ = f.Methods.Walk(func(m *TypedCallerMethod) any {
		if err := p.f.AddMethodByTypes(nil, ObjectTypes(m.types).Multi(), m.CallerMethod, false, nil); err != nil {
			return err
		}
		return nil
	}).(error); err != nil {
		return
	}

	t.propertiesMap[name] = p
	return
}

func (t *Class) AddCallerMethod(_ *VM, types ParamsTypes, handler CallerObject, override bool, onAdd func(tcm *TypedCallerMethod) error) (err error) {
	if len(types) == 0 {
		// overrides default constructor. uses Type.new to instantiate.
		override = true
	}
	err = t.new.f.Methods.Add(types, NewCallerMethod(t, handler), override, onAdd)
	return
}

func (t *Class) AddMethodByTypes(vm *VM, argTypes ParamsTypes, handler CallerObject, override bool, onAdd func(method *TypedCallerMethod) error) error {
	return t.new.AddMethodByTypes(vm, argTypes, handler, override, onAdd)
}

// New constructs an instance of t, initialising its fields from the given dict
// (defaults fill the rest). It is the Go-side entry point for creating an
// instance; from Gad, calling the class invokes Call/Construct.
// New constructs an instance of t, running any matching custom constructor. It
// is a typed wrapper over Call usable from Go (inside or outside the VM loop):
//
//	inst, err := cls.New(Call{VM: vm, Args: Args{Array{a, b}}})
func (t *Class) New(c Call) (*ClassInstance, error) {
	o, err := t.Call(c)
	if err != nil {
		return nil, err
	}
	return o.(*ClassInstance), nil
}

// NewInstanceWithFields allocates an instance of t and runs Init with the given
// field values (applying defaults and inherited fields).
func (t *Class) NewInstanceWithFields(vm *VM, fields Dict) (*ClassInstance, error) {
	instance := t.NewInstance()
	return instance, instance.Init(vm, fields)
}

// MetaAutoGroupKeys is the metadata of a class whose groups' keys resolve
// by themselves: `[autoGroupKeys] class C { a str; { b int } }` takes `b`
// given flat — `C(; b=1)`, `{b: 1} :> C` — into its group `$1`, reads it
// flat (`c.b`), and makes each group an instance of its class even when
// none of its fields is given (an optional one, `? { … }`, stays nil then).
// Without it (the default), a group's keys are required under it: `$1`
// given whole, `{$1: {b: 1}}`, and read `c.$1.b`. The classes of its groups
// have it too. An application that reads a class as a form of flat paths
// (a schema form) sets it (SetAutoGroupKeys).
const MetaAutoGroupKeys = "autoGroupKeys"

// AutoGroupKeys says the class has [autoGroupKeys] (MetaAutoGroupKeys).
func (t *Class) AutoGroupKeys() bool {
	v := t.Meta.Get(Str(MetaAutoGroupKeys))
	return v != nil && !v.IsFalsy()
}

// SetAutoGroupKeys sets [autoGroupKeys] on the class, and on the classes of
// its groups — and of theirs.
func (t *Class) SetAutoGroupKeys(on bool) {
	if t.AutoGroupKeys() != on {
		var meta KeyValueArray
		for _, kv := range t.Meta {
			if kv.K.ToString() != MetaAutoGroupKeys {
				meta = append(meta, kv)
			}
		}
		t.Meta = append(meta, &KeyValue{K: Str(MetaAutoGroupKeys), V: Bool(on)})
	}
	for name, f := range t.fieldsMap {
		if !IsGroupFieldName(name) || len(f.Types) != 1 {
			continue
		}
		if cls, ok := f.Types[0].(*Class); ok {
			cls.SetAutoGroupKeys(on)
		}
	}
}

// coerceFrom implements `src :> Class`: it builds an instance of t taking, for
// each field t declares (its own or a parent's), the matching value from src (a
// dict of the source's members). Source keys t does not declare are dropped, and
// t's own field types/coercions/defaults apply — so it converts between shapes,
// e.g. a `User{name, isAdmin}` becomes a `Tag{name}`.
func (t *Class) coerceFrom(vm *VM, src Dict) (Object, error) {
	fields := make(Dict, len(src))
	for name, v := range src {
		// [autoGroupKeys]: a field of a group (`{ … }`) is the record's own
		if t.declaresField(name) || (t.AutoGroupKeys() && t.groupDeclaring(name) != nil) {
			fields[name] = v
		}
	}
	return t.NewInstanceWithFields(vm, fields)
}

// declaresField reports whether t or one of its parents declares a field named
// name.
func (t *Class) declaresField(name string) bool {
	if _, ok := t.fieldsMap[name]; ok {
		return true
	}
	for _, p := range t.parents {
		if p.Type.declaresField(name) {
			return true
		}
	}
	return false
}

// NewInstance allocates an uninitialised instance of t (its fields are not yet
// populated; call Init or use NewInstanceWithFields).
func (t *Class) NewInstance() (o *ClassInstance) {
	return &ClassInstance{class: t}
}

// Construct re-initialises an already-allocated `this` instance (passed as the
// first argument) from the call's named args. It backs `instance.@new` and
// `MyClass.new(this; …)`.
func (t *Class) Construct(c Call) (o Object, err error) {
	arg := &Arg{
		Name:          "this",
		TypeAssertion: TypeAssertionFromTypes(t),
	}
	if err = c.Args.Destructure(arg); err != nil {
		return
	}

	this := arg.Value.(*ClassInstance)
	return this, this.Init(c.VM, c.NamedArgs.Dict())
}

// constructDefault is the class's default new-handler: it initialises the
// in-progress instance (carried by the ClassInitiator passed as the `new` first
// argument) from the call's named args. It is the base case of every custom
// constructor's `new(; fields)` super-call and the fallback when no user `new`
// handler matches.
func (t *Class) constructDefault(c Call) (Object, error) {
	in, _ := c.Args.Shift().(*ClassInitiator)
	if in == nil {
		return nil, ErrNewClassInstance.NewError("default constructor called without an initiator")
	}
	return in.instance, in.instance.Init(c.VM, c.NamedArgs.Dict())
}

// Call constructs a new instance. Calling a Class value (`MyClass(…)`, in the VM
// or from Go via Class.Call(Call{VM: vm, …})) allocates an uninitialised instance,
// wraps it in a ClassInitiator and dispatches to the matching constructor, which
// receives the initiator as its `new` first parameter. The constructor body
// builds the instance with a `new(; fields)` super-call (see ClassInitiator.Call).
func (t *Class) Call(c Call) (_ Object, err error) {
	return (&ClassInitiator{instance: t.NewInstance()}).Call(c)
}

func (t *Class) IsChildOf(p ObjectType) bool {
	if st, _ := p.(*Class); st != nil {
		for _, p := range t.parents {
			if st == p.Type || p.Type.IsChildOf(st) {
				return true
			}
		}
	}
	return false
}

func (t *Class) RawParents() []*ClassParent {
	return t.parents
}

func (t *Class) Parents() (r Array) {
	r = make(Array, len(t.parents))
	for i, p := range t.parents {
		r[i] = Dict{"alias": Str(p.Alias), "type": p.Type}
	}
	return r
}

func (t *Class) RawFields() (r []*ClassField) {
	r = make([]*ClassField, len(t.fieldsMap))
	for _, field := range t.fieldsMap {
		r[field.index] = field
	}
	return
}

// IsGroupName says name is a group's: `$N` — the field a `{ … }` of a body
// is, or one written so by hand (`$1 class { … }`, the same field).
func IsGroupName(name string) bool {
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

// Groups are its groups (`{ … }` in its body: the fields `$1`, `$2`, …), in
// the order it declares them: `Class.@groups`.
func (t *Class) Groups() (r Array) {
	r = Array{}
	for _, f := range t.RawFields() {
		if IsGroupName(f.Name) {
			r = append(r, f)
		}
	}
	return r
}

// FieldNames are the names of its fields, in the order it declares them.
func (t *Class) FieldNames() []string {
	fields := t.RawFields()
	names := make([]string, len(fields))
	for i, f := range fields {
		names[i] = f.Name
	}
	return names
}

func (t *Class) Fields() (d Dict) {
	d = make(Dict, len(t.fieldsMap))
	for _, field := range t.fieldsMap {
		d[field.Name] = field
	}
	return d
}

func (t *Class) CallFieldsOf(c Call) (ret Object, err error) {
	var obj = &Arg{
		Name:          "obj",
		TypeAssertion: TypeAssertionFromTypes(t),
	}
	if err = c.Args.Destructure(obj); err != nil {
		return
	}
	return obj.Value.(*ClassInstance).fields, nil
}

func (t *Class) CallAddProperties(call Call) (err error) {
	var (
		items = &Arg{
			Name:          "items",
			TypeAssertion: TypeAssertionFromTypes(TDict, TKeyValueArray),
		}
	)

	if err = call.Args.Destructure(items); err != nil {
		return
	}

	for _, kv := range spreadItems(items.Value) {
		name, value := kv.K.ToString(), kv.V
		switch v := value.(type) {
		case *Func:
			if _, err = t.CallAddProperty(Call{VM: call.VM, Args: Args{{Str(name), v}}}); err != nil {
				return
			}
		case Dict, KeyValueArray:
			if err = t.addPropertySpec(call.VM, name, spreadItems(v)); err != nil {
				return
			}
		default:
			return ErrClassMethodRegister.NewErrorf("method %v: unexpected value type: %T", name, v.Type().Name())
		}
	}

	return
}

// addPropertySpec adds the property name a `**Expr` gives by a spec
// `{get, set, meta}`: its getter, its setter (or a list of them, by type) and
// its metadata.
func (t *Class) addPropertySpec(vm *VM, name string, spec KeyValueArray) error {
	if _, ok := t.propertiesMap[name]; ok {
		return ErrClassPropertyRegister.NewErrorf("property %s already exists", name)
	}
	p := NewClassProperty(t, name)
	add := func(key string, params int, h Object) error {
		fn, ok := h.(CallerObject)
		if !ok || !IsFunction(fn) {
			return ErrType.NewError(fmt.Sprintf("prop %q: %s is a function, not %s", name, key, h.Type().Name()))
		}
		return SplitCaller(vm, fn, func(co CallerObject, types ParamsTypes) error {
			if len(types) != params {
				return ErrClassPropertyRegister.NewErrorf("prop %q: %s takes %d parameter(s), not %d", name, key, params, len(types))
			}
			return p.AddMethodByTypes(vm, types, co, false, nil)
		})
	}
	for _, kv := range spec {
		switch key := kv.K.ToString(); key {
		case "get":
			if err := add(key, 1, kv.V); err != nil {
				return err
			}
		case "set":
			setters, ok := kv.V.(Array)
			if !ok {
				setters = Array{kv.V}
			}
			for _, s := range setters {
				if err := add(key, 2, s); err != nil {
					return err
				}
			}
		case "meta":
			var ok bool
			if p.f.Meta, ok = specMeta(kv.V); !ok {
				return ErrType.NewError(fmt.Sprintf("prop %q: meta is a dict or a key-value array, not %s", name, kv.V.Type().Name()))
			}
		default:
			return ErrType.NewError(fmt.Sprintf("prop %q: no %q in its spec (get, set, meta)", name, key))
		}
	}
	if !p.f.HasCallerMethods() {
		return ErrClassPropertyRegister.NewErrorf("prop %q: no get and no set in its spec", name)
	}
	t.propertiesMap[name] = p
	return nil
}

func (t *Class) CallAddProperty(c Call) (ret Object, err error) {
	var (
		name = &Arg{
			Name:          "name",
			TypeAssertion: TypeAssertionFromTypes(TStr),
		}

		f = &Arg{
			Name:          "func",
			TypeAssertion: TypeAssertionFromTypes(TFunc),
		}
	)

	if err = c.Args.Destructure(name, f); err != nil {
		return
	}

	return Nil, t.AddProperty(name.Value.ToString(), f.Value.(*Func))
}

func (t *Class) CallGetProperty(c Call) (ret Object, err error) {
	name := &Arg{
		Name:          "name",
		TypeAssertion: TypeAssertionFromTypes(TStr),
	}

	if err = c.Args.Destructure(name); err != nil {
		return
	}

	p := t.propertiesMap[name.Value.ToString()]

	if p == nil {
		return Nil, nil
	}

	return p, nil
}

func (t *Class) GetIndexMethod(_ *VM, index Object) (ret Object, err error) {
	var ok bool
	if ret, ok = t.methodsMap[index.ToString()]; !ok {
		err = ErrInvalidIndex.NewError(index.ToString())
	}
	return
}

func (t *Class) AddMethodIndex(c Call) (ret Object, err error) {
	var (
		pName = &Arg{
			Name:          "name",
			TypeAssertion: TypeAssertionFromTypes(TStr),
		}
		pHandlers = &Arg{
			Name:          "handlers",
			TypeAssertion: TypeAssertionFromTypes(TArray).Options(WithRawCallable()),
		}
		pOverride = &NamedArgVar{
			Name:          "override",
			TypeAssertion: NewTypeAssertion(TypeAssertions(WithFlag())),
		}
	)

	if err = c.Args.Destructure(pName, pHandlers); err != nil {
		return
	}

	if err = c.NamedArgs.Get(pOverride); err != nil {
		return
	}

	var (
		name     = pName.Value.ToString()
		handlers Array
		override = !pOverride.IsFalsy()
		tm       = t.methodsMap[name]
		i        int

		h = func(h CallerObject, cb func(co CallerObject, types ParamsTypes) error) {
			if !IsFunction(h) {
				err = ErrClassMethodRegister.NewError(
					fmt.Sprintf("set[%d]: is not a raw caller object", i),
				)
				return
			}

			if err = SplitCaller(c.VM, h, cb); err != nil {
				return
			}

			i++
		}
	)

	switch pHandlers.Value.(type) {
	case Array:
		handlers = pHandlers.Value.(Array)
	case CallerObject:
		handlers = Array{pHandlers.Value}
	}

	if len(handlers) == 0 {
		return nil, ErrClassMethodRegister.NewError("no handlers")
	}

	// A `met Class.NAME(...)` that names an existing property adds/overrides its
	// getter (1 param) or setter (2 params) rather than creating a shadowing
	// method, so `met ~Class.prop($old, this, v)` can wrap a setter.
	if p := t.propertiesMap[name]; p != nil {
		for _, handler := range handlers {
			h(handler.(CallerObject), func(co CallerObject, types ParamsTypes) error {
				return p.AddMethodByTypes(c.VM, types, co, override, nil)
			})
			if err != nil {
				return nil, err
			}
		}
		return p, nil
	}

	if tm == nil {
		tm = NewClassMethod(name, t)

		defer func() {
			if err == nil {
				t.methodsMap[name] = tm
			}
		}()
	}

	for _, handler := range handlers {
		h(handler.(CallerObject), func(co CallerObject, types ParamsTypes) (err error) {
			m := NewCallerMethod(t, co)
			if err = tm.f.Methods.Add(types, m, override, nil); err != nil {
				return ErrClassMethodRegister.NewError(
					fmt.Sprintf("set[%d]: %v", i, err.Error()),
				)
			}
			return
		})
	}

	return tm, nil
}

func (t *Class) CallAddMethods(call Call) (err error) {
	var (
		elements KeyValueArray
		items    = &Arg{
			Name:          "items",
			TypeAssertion: TypeAssertionFromTypes(TDict, TKeyValueArray, TArray),
		}
	)

	if err = call.Args.Destructure(items); err != nil {
		return
	}

	switch t := items.Value.(type) {
	case KeyValueArray:
		t = t.Normalized() // its resets applied (one built in Go may hold them)
		elements = t
	case Dict:
		elements = t.ToKeyValueArray()
	case Array:
		for i, v := range t {
			switch t := v.(type) {
			case *KeyValue:
				elements = append(elements, t)
			case *Func:
				if t.Name() == "" {
					return ErrClassMethodRegister.NewErrorf("method %d (%s): is anonymous", i, t.ToString())
				}
				elements = append(elements, &KeyValue{K: Str(t.name), V: t})
			case *CompiledFunction:
				if t.FuncName == "" {
					return ErrClassMethodRegister.NewErrorf("method %d (%s): is anonymous", i, t.ToString())
				}
				elements = append(elements, &KeyValue{K: Str(t.FuncName), V: t})
			default:
				return ErrClassMethodRegister.NewErrorf("method %d: is not a *KeyValue or named function", i)
			}
		}
	}

	for _, value := range elements {
		name := value.K.ToString()
		spec := value.V
		if kva, ok := spec.(KeyValueArray); ok {
			spec = kva.Normalized().ToDict() // `(; handlers=…, meta=(; …))`
		}
		switch v := spec.(type) {
		case Dict:
			meta, ok := specMeta(v["meta"])
			if !ok {
				return ErrType.NewError(fmt.Sprintf("method %q: meta is a dict or a key-value array, not %s", name, v["meta"].Type().Name()))
			}
			handlers := v["handlers"]
			override := Flag(ObjectOrNil(v["override"]).IsFalsy())
			if IsNil(handlers) {
				return ErrClassMethodRegister.NewErrorf("method %v: no handlers found", name)
			}
			if _, err = t.AddMethodIndex(Call{VM: call.VM, Args: Args{{value.K, handlers}}, NamedArgs: *Dict{"override": override}.ToNamedArgs()}); err != nil {
				return
			}
			if meta != nil {
				if p := t.propertiesMap[name]; p != nil {
					p.f.Meta = meta
				} else {
					t.methodsMap[name].f.Meta = meta
				}
			}
		case Array:
			if _, err = t.AddMethodIndex(Call{VM: call.VM, Args: Args{{value.K, v}}}); err != nil {
				return
			}
		case CallerObject:
			if _, err = t.AddMethodIndex(Call{VM: call.VM, Args: Args{{value.K, v}}}); err != nil {
				return
			}
		default:
			return ErrClassMethodRegister.NewErrorf("method %v: unexpected value type: %T", name, v.Type().Name())
		}
	}

	return
}

func (t *Class) CallAddFields(call Call) (err error) {
	var (
		items = &Arg{
			Name:          "items",
			TypeAssertion: TypeAssertionFromTypes(TKeyValueArray, TDict),
		}
	)

	if err = call.Args.Destructure(items); err != nil {
		return
	}

	for _, value := range fieldItems(items.Value) {
		f := &ClassField{class: t}
		switch tk := value.K.(type) {
		case *TypedIdent:
			types := make(FieldTypes, len(tk.Types))
			for i, t := range tk.Types {
				types[i] = t.(TypeAssigner)
			}
			f.Name = tk.Name
			f.Types = types
			f.Nullable = tk.Nullable
		default:
			f.Name = value.K.ToString()
		}

		switch tv := value.V.(type) {
		case *NilType, Flag:
		case KeyValueArray:
			tv = tv.Normalized() // its resets applied (one built in Go may hold them)
			// The spec form `(; meta=<kva>, default=<value>)` — emitted for a field
			// that carries `[k=v, …]` metadata (see classFieldsExpr).
			for _, kv := range tv {
				switch kv.K.ToString() {
				case "meta":
					var ok bool
					if f.Meta, ok = specMeta(kv.V); !ok {
						return ErrType.NewError(fmt.Sprintf("field %q: meta is a dict or a key-value array, not %s", f.Name, kv.V.Type().Name()))
					}
				case "default":
					if _, isFlag := kv.V.(Flag); !isFlag && kv.V != Nil {
						f.Value = kv.V
					}
				case "types":
					// the spec of a field given at run time (`**Expr`), which
					// has no typed name to carry them
					types, _ := kv.V.(Array)
					for _, typ := range types {
						ta, ok := typ.(TypeAssigner)
						if !ok {
							return ErrType.NewError(fmt.Sprintf("field %q: %s is not a type", f.Name, typ.Type().Name()))
						}
						f.Types = append(f.Types, ta)
					}
				case "nullable":
					f.Nullable = !kv.V.IsFalsy()
				}
			}
		default:
			f.Value = tv
		}
		if err = t.AddField(f); err != nil {
			return
		}
	}
	return nil
}

// fieldItems are the fields a `fields` argument gives: a key-value array as
// it is, in its order; a dict by its keys, sorted — a dict has no order of its
// own, and the fields of a class have one.
func fieldItems(o Object) KeyValueArray {
	switch v := o.(type) {
	case KeyValueArray:
		v = v.Normalized() // its resets applied (one built in Go may hold them)
		return v
	case Dict:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make(KeyValueArray, len(keys))
		for i, k := range keys {
			out[i] = &KeyValue{K: Str(k), V: v[k]}
		}
		return out
	}
	return nil
}

// addSpread adds the members a `**Expr` class body item gives: EXPR is a dict
// (or a key-value array) of `fields` (as the declared ones are given — a name
// to a default, or to a spec `(; types=[…], nullable=true, meta=(; …),
// default=…)`), `methods` — a function, or a spec `{handlers, meta}` — and
// `props` — a function, or a spec `{get, set, meta}`.
func (t *Class) addSpread(vm *VM, item Object) error {
	var get func(key string) Object
	switch v := item.(type) {
	case Dict:
		get = func(key string) Object { return v[key] }
	case KeyValueArray:
		v = v.Normalized() // its resets applied (one built in Go may hold them)
		get = func(key string) Object {
			for _, kv := range v {
				if kv.K.ToString() == key {
					return kv.V
				}
			}
			return nil
		}
	case *NilType:
		return nil
	default:
		return ErrType.NewError(fmt.Sprintf("class %s: **Expr expects a dict of fields, methods and props, got %s",
			t.Name(), item.Type().Name()))
	}
	if f := get("fields"); f != nil && f != Nil {
		if err := t.CallAddFields(Call{VM: vm, Args: Args{Array{f}}}); err != nil {
			return err
		}
	}
	if m := get("methods"); m != nil && m != Nil {
		if err := t.CallAddMethods(Call{VM: vm, Args: Args{Array{m}}}); err != nil {
			return err
		}
	}
	if p := get("props"); p != nil && p != Nil {
		if err := t.CallAddProperties(Call{VM: vm, Args: Args{Array{p}}}); err != nil {
			return err
		}
	}
	return nil
}

// CallExtends adds parent classes. Each argument is a parent spec:
//
//   - a class: `A`;
//   - a key-value pair `[alias=A]`: A under that alias;
//   - a key-value array `(; a=A, b=B)`: each pair is an aliased parent;
//   - an array of specs, flattened recursively: `[A, [b=B]]` — so a class body
//     may spread a parent list, `*[A, B]` or `*parents` with `parents := [A, B]`.
//
// The `*A: alias` body form compiles to `[alias=A]`.
func (t *Class) CallExtends(c Call) (err error) {
	if err = c.Args.CheckMinLen(1); err != nil {
		return
	}

	return c.Args.WalkE(func(i int, arg Object) error {
		return t.extendsSpec(strconv.Itoa(i)+"st", arg)
	})
}

// extendsSpec adds the parent(s) one CallExtends spec names (see CallExtends).
func (t *Class) extendsSpec(argName string, arg Object) error {
	switch v := arg.(type) {
	case *Class:
		t.Extends(v, "")
		return nil
	case *KeyValue:
		return t.extendsAliased(argName, v)
	case KeyValueArray:
		v = v.Normalized() // its resets applied (one built in Go may hold them)
		for _, kv := range v {
			if err := t.extendsAliased(argName, kv); err != nil {
				return err
			}
		}
		return nil
	case Array:
		for _, e := range v {
			if err := t.extendsSpec(argName, e); err != nil {
				return err
			}
		}
		return nil
	}
	return NewArgumentTypeError(argName, "class|[alias=class]|array[class|[alias=class]]", arg.Type().Name())
}

// extendsAliased adds the `[alias=Parent]` parent: the key is the alias, the
// value the parent class.
func (t *Class) extendsAliased(argName string, kv *KeyValue) error {
	parent, ok := kv.V.(*Class)
	if !ok {
		return NewArgumentTypeError(argName+" ("+kv.K.ToString()+")", "class", kv.V.Type().Name())
	}
	t.Extends(parent, kv.K.ToString())
	return nil
}

// useMixins records the mixins pulled in with `use A, B` (t.mixins, its
// `@mixins`) and merges their members into the class. Each used mixin's lineage
// (its parent mixins before itself) is flattened and deduplicated first-wins, so
// a mixin appearing more than once across the hierarchy or the use list is merged
// only once. The flattened list drives the per-construction field initialisation
// (see ClassInstance.Init).
func (t *Class) useMixins(vm *VM, arr Array) (err error) {
	seen := map[*Mixin]bool{}
	var (
		flat []*Mixin
		// each mixin of the use, with its lineage: the fields it adds
		each [][]*Mixin
	)
	for i, v := range arr {
		m, ok := v.(*Mixin)
		if !ok {
			return NewArgumentTypeError(strconv.Itoa(i)+"st (use)", "Mixin", v.Type().Name())
		}
		t.mixins = append(t.mixins, m)
		var own []*Mixin
		m.lineage(seen, &own)
		flat = append(flat, own...)
		each = append(each, own)
	}
	t.mixinsFlat = flat
	for _, own := range each {
		n := len(t.fieldsMap)
		for _, m := range own {
			if err = t.mergeMixinMembers(vm, m); err != nil {
				return
			}
		}
		t.mixinFields = append(t.mixinFields, t.fieldNamesFrom(n))
	}
	return
}

// fieldNamesFrom are the names of its fields of index n on — the ones added
// since it had n —, in order.
func (t *Class) fieldNamesFrom(n int) []string {
	names := t.FieldNames()
	if n > len(names) {
		return nil
	}
	return append([]string(nil), names[n:]...)
}

// walkFlat calls own with each name of its fields and parent with the index
// of each of its parents, in the order of `@flat`: an `[ordered]` class's as
// its body declares them — its fields, parents, mixins and spreads where
// written —, else its parents' first, then its fields. A name may come more
// than once (the callers keep the first).
func (t *Class) walkFlat(own func(name string), parent func(i int)) {
	if t.order != nil {
		for _, it := range t.order {
			kind, v, _ := strings.Cut(it, ":")
			i, _ := strconv.Atoi(v)
			switch kind {
			case "f":
				own(v)
			case "p":
				if i < len(t.parents) {
					parent(i)
				}
			case "u":
				if i < len(t.mixinFields) {
					for _, n := range t.mixinFields[i] {
						own(n)
					}
				}
			case "s":
				if i < len(t.spreadFields) {
					for _, n := range t.spreadFields[i] {
						own(n)
					}
				}
			}
		}
	} else {
		for i := range t.parents {
			parent(i)
		}
	}
	// what the order did not place (added otherwise), after
	for _, n := range t.FieldNames() {
		own(n)
	}
}

// FlatFields are its fields and its parents', flat — `@flat` —: in the order
// of walkFlat, a name once, where it is first declared; a field the class (or
// a nearer parent) declares again, its own.
func (t *Class) FlatFields() []*ClassField {
	seen := map[string]bool{}
	var out []*ClassField
	var walk func(c *Class)
	walk = func(c *Class) {
		c.walkFlat(func(name string) {
			if seen[name] || c.fieldsMap[name] == nil {
				return
			}
			seen[name] = true
			out = append(out, t.nearestField(name))
		}, func(i int) { walk(c.parents[i].Type) })
	}
	walk(t)
	return out
}

// nearestField is the field name of the nearest class declaring it: its own,
// else its parents', in their order.
func (t *Class) nearestField(name string) *ClassField {
	if f := t.fieldsMap[name]; f != nil {
		return f
	}
	for _, p := range t.parents {
		if f := p.Type.nearestField(name); f != nil {
			return f
		}
	}
	return nil
}

// Flat is FlatFields by name: `Class.@flat`.
func (t *Class) Flat() KeyValueArray {
	fields := t.FlatFields()
	out := make(KeyValueArray, len(fields))
	for i, f := range fields {
		out[i] = &KeyValue{K: Str(f.Name), V: f}
	}
	return out
}

// mergeMixinMembers registers the mixin's own fields, properties and methods on
// the class, skipping any member whose name the class already declares (so a name
// already provided by the class or an earlier mixin wins).
func (t *Class) mergeMixinMembers(vm *VM, m *Mixin) (err error) {
	if len(m.rawFields) > 0 {
		var add KeyValueArray
		for _, kv := range m.rawFields {
			if _, exists := t.fieldsMap[mixinFieldName(kv.K)]; !exists {
				add = append(add, kv)
			}
		}
		if len(add) > 0 {
			if err = t.CallAddFields(Call{VM: vm, Args: Args{Array{add}}}); err != nil {
				return
			}
		}
	}
	if len(m.rawProps) > 0 {
		add := Dict{}
		for k, v := range m.rawProps {
			if _, exists := t.propertiesMap[k]; !exists {
				add[k] = v
			}
		}
		if len(add) > 0 {
			if err = t.CallAddProperties(Call{VM: vm, Args: Args{Array{add}}}); err != nil {
				return
			}
		}
	}
	if m.rawMethods != nil {
		if add := t.filterNewMethods(m.rawMethods); len(add) > 0 {
			if err = t.CallAddMethods(Call{VM: vm, Args: Args{Array{add}}}); err != nil {
				return
			}
		}
	}
	return
}

// filterNewMethods returns the entries of a mixin's raw `methods` value (an
// Array of named callables, a Dict or a KeyValueArray) whose method name the
// class does not already declare.
func (t *Class) filterNewMethods(methods Object) (add Array) {
	keep := func(name string, v Object) {
		if _, exists := t.methodsMap[name]; !exists {
			add = append(add, &KeyValue{K: Str(name), V: v})
		}
	}
	switch mt := methods.(type) {
	case Array:
		for _, v := range mt {
			switch fn := v.(type) {
			case *KeyValue:
				keep(fn.K.ToString(), fn.V)
			case *Func:
				keep(fn.Name(), fn)
			case *CompiledFunction:
				keep(fn.FuncName, fn)
			}
		}
	case KeyValueArray:
		mt = mt.Normalized() // its resets applied (one built in Go may hold them)
		for _, kv := range mt {
			keep(kv.K.ToString(), kv.V)
		}
	case Dict:
		for k, v := range mt {
			keep(k, v)
		}
	}
	return
}

// mixinFieldName returns the field name of a raw `fields` key (a *TypedIdent for
// a typed field, otherwise the key's string form).
func mixinFieldName(k Object) string {
	if ti, ok := k.(*TypedIdent); ok {
		return ti.Name
	}
	return k.ToString()
}

// Mixins returns the mixins the class pulls in with `use` (its `@mixins`).
func (t *Class) Mixins() (r Array) {
	r = make(Array, len(t.mixins))
	for i, m := range t.mixins {
		r[i] = m
	}
	return
}

func (t *Class) CallAddNewHandlers(c Call) (err error) {
	if err = c.Args.CheckMinLen(1); err != nil {
		return
	}

	return c.Args.WalkE(func(i int, arg Object) (err error) {
		return SplitCaller(c.VM, arg, func(co CallerObject, types ParamsTypes) (err error) {
			err = t.AddCallerMethod(c.VM, types, co, false, nil)
			return
		})
	})
}

func (t *Class) CallName(name string, c Call) (ret Object, err error) {
	switch name {
	case "new":
		return t.Construct(c)
	case "fields":
		return t.Fields(), nil
	case "fieldsOf":
		return t.CallFieldsOf(c)
	case "addProperty":
		return t.CallAddProperty(c)
	case "addProperties":
		return t, t.CallAddProperties(c)
	case "getProperty":
		return t.CallGetProperty(c)
	case "addFields":
		return t, t.CallAddFields(c)
	case "addMethod":
		return t.AddMethodIndex(c)
	case "addMethods":
		return t, t.CallAddMethods(c)
	case "extends":
		return t, t.CallExtends(c)
	case "addNewHandleres":
		return t, t.CallAddNewHandlers(c)
	}
	return nil, ErrInvalidIndex.NewError(name)
}

func (t *Class) GetProperty(name string) *ClassProperty {
	return t.propertiesMap[name]
}

func (t *Class) Properties() (d Dict) {
	d = make(Dict, len(t.propertiesMap))

	for name, p := range t.propertiesMap {
		d[name] = p
	}

	return d
}

func (t *Class) Methods() (d Dict) {
	d = make(Dict, len(t.methodsMap))
	for name, m := range t.methodsMap {
		d[name] = m
	}
	return d
}

func (t *Class) Repr() string {
	return "class " + t.FullName()
}

func (t *Class) Print(state *PrinterState) error {
	if state.options.IsTypesAsFullNames() {
		return state.WriteString(t.Repr())
	}

	d := Dict{
		"fields":  t.Fields(),
		"props":   t.Properties(),
		"methods": t.Methods(),
		"new":     t.new,
	}

	defer state.options.Backup(PrintStateOptionSortKeys)()
	state.options.SetSortKeys(PrintStateOptionSortTypeAscending)
	defer state.WrapReprString("class " + t.FullName())()
	return d.PrintObject(state, nil)
}

func (t *Class) IndexGet(vm *VM, index Object) (value Object, err error) {
	key := index.ToString()
	switch key {
	case "@fields":
		return t.Fields(), nil
	case "@flat":
		return t.Flat(), nil
	case "@groups":
		return t.Groups(), nil
	case "@props":
		return t.Properties(), nil
	case "@methods":
		return t.Methods(), nil
	case "@parents":
		return t.Parents(), nil
	case "@mixins":
		return t.Mixins(), nil
	case "@name":
		return Str(t.name), nil
	case "@module":
		return vm.ModuleFromIndex(t.module.Index), nil
	case "@meta":
		return metaObject(t.Meta), nil
	case "@tparams":
		return metaObject(t.TParams), nil
	default:
		if v := t.fieldsMap[key]; v != nil {
			return v, nil
		}
		if v := t.propertiesMap[key]; v != nil {
			return v, nil
		}

		if v := t.methodsMap[key]; v != nil {
			return v, nil
		}
		return nil, ErrInvalidIndex.NewError(index.ToString())
	}
}

var (
	_ Object       = &Class{}
	_ CallerObject = &Class{}
)

func (t *Class) ToString() string {
	return string(MustToStr(nil, t))
}

// Equal implements Object interface.
func (t *Class) Equal(right Object) bool {
	v, ok := right.(*Class)
	if !ok {
		return false
	}
	return v == t
}

func (Class) IsFalsy() bool { return false }

// A class compares as greater than nil and is otherwise not comparable, so
// `class < nil` / `class <= nil` are false and `class > nil` / `class >= nil`
// are true; any other operand is unsupported.
func (t *Class) BinOpLess(_ *VM, right Object) (Object, error) {
	return t.cmpNil(token.Less, right, False)
}
func (t *Class) BinOpLessEq(_ *VM, right Object) (Object, error) {
	return t.cmpNil(token.LessEq, right, False)
}
func (t *Class) BinOpGreater(_ *VM, right Object) (Object, error) {
	return t.cmpNil(token.Greater, right, True)
}
func (t *Class) BinOpGreaterEq(_ *VM, right Object) (Object, error) {
	return t.cmpNil(token.GreaterEq, right, True)
}

// cmpNil returns ifNil when right is nil, otherwise an unsupported-operand error.
func (t *Class) cmpNil(tok token.Token, right Object, ifNil Bool) (Object, error) {
	if right == Nil {
		return ifNil, nil
	}
	return nil, NewOperandTypeError(tok.String(), t.Type().Name(), right.Type().Name())
}
