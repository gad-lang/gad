package gad

import (
	"reflect"

	"github.com/gad-lang/gad/repr"
)

var (
	TAny                         = NewType("any")
	TModule                      = NewType("Module", TAny)
	TStaticModule                = NewType("ModuleSpec", TAny)
	TSymbol                      = NewType("Symbol", TAny)
	TIterationStateFlag          = NewType("IterationStateFlag", TAny)
	IterationStop                = NewType("IterationStop", TIterationStateFlag)
	IterationSkip                = NewType("IterationSkip", TIterationStateFlag)
	TBase                        = NewType("Base", TAny)
	TClass                       = NewType("Class", TBase)
	TMixin                       = NewType("Mixin", TBase)
	TClassConstructor            = NewType("ClassConstructor", TBase)
	TClassInitiator              = NewType("ClassInitiator", TBase)
	TClassProperty               = NewType("ClassProperty", TBase)
	TClassMethod                 = NewType("ClassMethod", TBase)
	TClassField                  = NewType("ClassField", TBase)
	TClassInstanceMethod         = NewType("ClassInstanceMethod", TBase)
	TClassInstancePropertyGetter = NewType("ClassInstancePropertyGetter", TBase)
	TClassInstancePropertySetter = NewType("ClassInstancePropertySetter", TBase)
	TEmbedded                    = NewType("Embedded", TBase)
	TEmbeddedFS                  = NewType("EmbeddedFS", TBase)
	TIterator                    = NewType("Iterator", TAny)
	TIterabler                   = NewType("Iterabler", TAny)
	TNilIterator                 = NewType("NilIterator", TIterator)
	TStateIterator               = NewType("StateIterator", TIterator)
	TStrIterator                 = NewType("StrIterator", TIterator)
	TRawStrIterator              = NewType("RawStrIterator", TIterator)
	TArrayIterator               = NewType("ArrayIterator", TIterator)
	TDictIterator                = NewType("DictIterator", TIterator)
	TBytesIterator               = NewType("BytesIterator", TIterator)
	TKeyValueArrayIterator       = NewType("KeyValueArrayIterator", TIterator)
	TKeyValueArraysIterator      = NewType("KeyValueArraysIterator", TIterator)
	TArgsIterator                = NewType("ArgsIterator", TIterator)
	TReflectArrayIterator        = NewType("ReflectArrayIterator", TIterator)
	TReflectMapIterator          = NewType("ReflectMapIterator", TIterator)
	TReflectStructIterator       = NewType("ReflectStructIterator", TIterator)
	TKeysIterator                = NewType("KeysIterator", TIterator)
	TValuesIterator              = NewType("ValuesIterator", TIterator)
	TEnumerateIterator           = NewType("EnumerateIterator", TIterator)
	TItemsIterator               = NewType("ItemsIterator", TIterator)
	TCallbackIterator            = NewType("CallbackIterator", TIterator)
	TEachIterator                = NewType("EachIterator", TIterator)
	TMapIterator                 = NewType("MapIterator", TIterator)
	TFilterIterator              = NewType("FilterIterator", TIterator)
	TZipIterator                 = NewType("ZipIterator", TIterator)
	TPipedInvokeIterator         = NewType("PipedInvokeIterator", TIterator)
	TEmbeddedNodeEntriesIterator = NewType("EmbeddedNodeEntries", TIterator)
	TEnum                        = NewType("Enum", TIterator)
)

var (
	_ Object       = (*Type)(nil)
	_ ObjectType   = (*Type)(nil)
	_ CallerObject = (*Type)(nil)
	_ MethodCaller = (*Type)(nil)
)

func TypeToString(typeName string) string {
	return repr.Quote("Type " + repr.Quote(typeName))
}

type Type struct {
	Parent ObjectType
	Static Dict
	Module *ModuleSpec
	name   string
	*FuncSpec
	// origin is the type a copy (a VM's: Build) is of; nil, the type itself:
	// a copy is the type still (Equal, ===, the methods' keys)
	origin *Type
}

// root is the type t is: its origin, or t.
func (t *Type) root() *Type {
	if t.origin != nil {
		return t.origin
	}
	return t
}

func NewType(typeName string, parent ...ObjectType) (t *Type) {
	t = &Type{name: typeName}
	if len(parent) > 0 {
		t.Parent = parent[0]
	}
	t.FuncSpec = NewFuncSpec(t)
	return
}

func (Type) GadObjectType() {}

func (t *Type) AssignTo(_ *VM, obj Object, to TypeAssigner) (Object, error) {
	return assignByTypeChain(t, obj, to)
}

func (t *Type) CanAssign(obj Object) (bool, error) {
	return canAssignByType(t, obj)
}

func (t Type) Copy() Object {
	cp := &t
	// (a copy of a copy is of its origin; OwnType sets a first copy's, the
	// receiver a value here)
	cp.Static = Copy(t.Static)
	cp.FuncSpec = cp.FuncSpec.CopyWithTarget(cp)
	return cp
}

func (t *Type) GetModule() *ModuleSpec {
	return t.Module
}

func (t *Type) FuncSpecName() string {
	return "type " + ReprQuote(t.FullName())
}

func (t *Type) String() string {
	return string(MustToStr(nil, t))
}

func (t *Type) Print(state *PrinterState) (err error) {
	if ok, _ := state.options.TypesAsFullNames(); ok {
		return state.WriteString(t.FullName())
	}
	return t.PrintFuncWrapper(state, t)
}

func (t *Type) IndexGet(vm *VM, index Object) (value Object, err error) {
	// `iterator[K, V]` (issue #23): an iterator of those keys and values
	if t == TIterator {
		if _, isStr := index.(Str); !isStr {
			return iteratorOf(index), nil
		}
	}
	if t.Static == nil {
		return Dict{}.IndexGet(vm, index)
	}
	return t.Static.IndexGet(vm, index)
}

func (t *Type) IndexSet(vm *VM, index, value Object) (err error) {
	// a type the VM shares: its copy's statics (VM.OwnType)
	if own, err := vm.OwnType(t); err != nil {
		return err
	} else if own != t {
		return own.IndexSet(vm, index, value)
	}
	if t.Static == nil {
		t.Static = make(Dict)
	}
	return t.Static.IndexSet(vm, index, value)
}

func (t *Type) IndexDelete(vm *VM, index Object) (err error) {
	if own, err := vm.OwnType(t); err != nil {
		return err
	} else if own != t {
		return own.IndexDelete(vm, index)
	}
	if t.Static == nil {
		return
	}
	return t.Static.IndexDelete(vm, index)
}

func (t *Type) WithConstructor(handler CallerObject) *Type {
	t.defaul = handler
	return t
}

func (t *Type) WithStatic(d Dict) *Type {
	t.Static = d
	return t
}

func (t *Type) Constructor() CallerObject {
	return t.defaul
}

func (t *Type) Caller() CallerObject {
	return t.defaul
}

func (t *Type) IsFalsy() bool {
	return false
}

func (t *Type) Type() ObjectType {
	return t.Parent
}

func (t *Type) ToString() string {
	return t.FullName()
}

func (t *Type) Equal(right Object) bool {
	rt, _ := right.(*Type)
	// a copy (a VM's) is the type it is of
	return rt != nil && rt.root() == t.root()
}

func (t Type) Name() string {
	return t.name
}

func (t Type) FullName() string {
	if t.Module != nil {
		return t.Module.Name + "." + t.name
	}
	return t.name
}

func (Type) Getters() Dict {
	return nil
}

func (Type) Setters() Dict {
	return nil
}

func (Type) Fields() Dict {
	return nil
}

func (Type) Methods() Dict {
	return nil
}

func (Type) New(*VM, Dict) (Object, error) {
	return nil, ErrNotInitializable
}

var Types = map[reflect.Type]ObjectType{}

func RegisterBuiltinType(typ BuiltinType, name string, val any, init CallableFunc) *BuiltinObjType {
	if init == nil {
		init = func(call Call) (ret Object, err error) {
			return nil, ErrNotInitializable
		}
	}
	ot := NewBuiltinObjType(name).WithNew(init)
	ot.builtinType = typ
	BuiltinObjects[typ] = ot
	BuiltinsMap[name] = typ

	rt := reflect.TypeOf(val)
	for rt.Kind() == reflect.Ptr {
		rt = rt.Elem()
	}
	Types[rt] = ot
	return ot
}

func init() {
	// any(v) is v: what a type parameter constrained by nothing converts to
	TAny.defaul = &Function{
		FuncName: "any",
		Value: func(c Call) (Object, error) {
			if err := c.Args.CheckLen(1); err != nil {
				return nil, err
			}
			return c.Args.GetOnly(0), nil
		},
	}
}
