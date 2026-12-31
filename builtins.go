// Copyright (c) 2020-2023 Ozan Hacıbekiroğlu.
// Use of this source code is governed by a MIT License
// that can be found in the LICENSE file.

package gad

import (
	"fmt"
	"reflect"
	"sort"
	"sync"
)

//go:generate go run ./cmd/mkcallable -output builtins_zfuncs.go builtins.go

// BuiltinType represents a builtin type
type BuiltinType uint16

func (t BuiltinType) String() string {
	switch bt := BuiltinObjects[t].(type) {
	case *BuiltinFunction:
		return bt.FuncName
	case *BuiltinObjType:
		return bt.Name()
	case *BuiltinFunctionWithMethods:
		return bt.name
	case fmt.Stringer:
		return bt.String()
	default:
		return fmt.Sprintf("<unknown built-in type: %d>", t)
	}
}

// Builtins
const (
	BuiltinTypesBegin_ BuiltinType = iota
	// types
	BuiltinNil
	BuiltinAny
	BuiltinFlag
	BuiltinBool
	BuiltinInt
	BuiltinUint
	BuiltinFloat
	BuiltinDecimal
	BuiltinChar
	BuiltinRawStr
	BuiltinStr
	BuiltinBytes
	BuiltinArray
	BuiltinDict
	BuiltinSyncDic
	BuiltinKeyValue
	BuiltinKeyValueArray
	BuiltinError
	BuiltinBuffer
	BuiltinRegexp
	BuiltinRegexpStrsResult
	BuiltinRegexpStrsSliceResult
	BuiltinRegexpBytesResult
	BuiltinRegexpBytesSliceResult
	BuiltinIterator
	BuiltinZipIterator
	BuiltinMixedParams
	BuiltinPrinterState
	BuiltinTypedIdent
	BuiltinFunc
	BuiltinComputedValue
	// BuiltinProp is the builtin object type for getter/setter properties.
	BuiltinProp
	// BuiltinFunctionHeader is the builtin object type for func-header values.
	BuiltinFunctionHeader
	// BuiltinMethodInterface is the builtin object type for method interfaces.
	BuiltinMethodInterface
	// BuiltinInterface is the builtin object type for `interface { … }` values.
	BuiltinInterface
	// BuiltinArrayType is `arrayType`, the type of the array types (`type
	// []int`): its constructor builds one (`arrayType(int; depth=2)`).
	BuiltinArrayType
	// BuiltinDictType is `DictType`, the generic of the dict types:
	// `DictType[K, V]` (issue #19).
	BuiltinDictType
	// BuiltinKeyValueArrayType is `KeyValueArrayType` (issue #20).
	BuiltinKeyValueArrayType
	BuiltinTypesEnd_

	BuiltinStaticTypesStart_
	BuiltinStaticTypeBuiltinFunction
	BuiltinStaticTypeBoundInvoker
	BuiltinStaticTypeCallWrapper
	BuiltinStaticTypeCompiledFunction
	BuiltinStaticTypeFunction
	BuiltinStaticTypeKeyValueArrays
	BuiltinStaticTypeArgs
	BuiltinStaticTypeNamedArgs
	BuiltinStaticTypeObjectPtr
	BuiltinStaticTypeReader
	BuiltinStaticTypeWriter
	BuiltinStaticTypeDiscardWriter
	BuiltinStaticTypeObjectTypeArray
	BuiltinStaticTypeReflectMethod
	BuiltinStaticTypeIndexGetProxy
	BuiltinRange
	BuiltinStaticTypesEnd_

	BuiltinFunctionsBegin_
	BuiltinBinaryOperator
	BuiltinSelfAssignOperator
	BuiltinUnaryOperator
	BuiltinEnter
	BuiltinExit
	BuiltinRepr
	BuiltinCast
	BuiltinAppend
	BuiltinDelete
	BuiltinCopy
	BuiltinDeepCopy
	BuiltinRepeat
	BuiltinContains
	BuiltinLen
	BuiltinSort
	BuiltinSortReverse
	BuiltinFilter
	BuiltinMap
	BuiltinEach
	BuiltinReduce
	BuiltinTypeName
	BuiltinChars
	BuiltinClose
	BuiltinRead
	BuiltinWrite
	BuiltinPrint
	BuiltinPrintf
	BuiltinPrintln
	BuiltinSprintf
	BuiltinStdIO
	BuiltinWrap
	BuiltinNewClass
	BuiltinNewMixin
	BuiltinNewStaticType
	BuiltinNewTypedArrayType
	BuiltinNewTypedDictType
	BuiltinNewTypedKVAType
	BuiltinTypeOf
	BuiltinAddMethod
	BuiltinRawCaller
	BuiltinMakeArray
	BuiltinMakeArrayRest
	BuiltinCap
	BuiltinIterate
	BuiltinKeys
	BuiltinValues
	BuiltinItems
	BuiltinCollect
	BuiltinEnumerate
	BuiltinIteratorInput
	BuiltinVMPushWriter
	BuiltinVMPopWriter
	BuiltinOBStart
	BuiltinOBEnd
	BuiltinFlush
	BuiltinUserData
	BuiltinNamedParamTypeCheck
	BuiltinToArray

	BuiltinIs
	BuiltinIsError
	BuiltinIsInt
	BuiltinIsUint
	BuiltinIsFloat
	BuiltinIsChar
	BuiltinIsBool
	BuiltinIsStr
	BuiltinIsRawStr
	BuiltinIsBytes
	BuiltinIsDict
	BuiltinIsSyncDict
	BuiltinIsArray
	BuiltinIsNil
	BuiltinIsFunction
	BuiltinIsCallable
	BuiltinIsIterable
	BuiltinIsIterator
	BuiltinImplements
	BuiltinMethodFromArgs

	BuiltinFunctionsEnd_
	BuiltinErrorsBegin_
	// errors
	BuiltinWrongNumArgumentsError
	BuiltinInvalidOperatorError
	BuiltinIndexOutOfBoundsError
	BuiltinNotIterableError
	BuiltinNotIndexableError
	BuiltinNotIndexAssignableError
	BuiltinNotCallableError
	BuiltinNotImplementedError
	BuiltinZeroDivisionError
	BuiltinTypeError
	BuiltinErrorsEnd_

	BuiltinConstantsBegin_
	BuiltinDiscardWriter
	BuiltinConstantsEnd_

	// Builtin module namespaces (stdlib modules exposed without `import`).
	GroupBuiltinModulesBegin
	BuiltinModuleBase64
	BuiltinModuleStrings
	BuiltinModuleTime
	BuiltinModuleFmt
	BuiltinModuleGad
	BuiltinModuleReflect
	GroupBuiltinModulesEnd

	GroupBuiltinBinaryOperatorsBegin
	BuiltinBinaryOperatorAdd
	BuiltinBinaryOperatorSub
	BuiltinBinaryOperatorMul
	BuiltinBinaryOperatorPow
	BuiltinBinaryOperatorQuo
	BuiltinBinaryOperatorRem
	BuiltinBinaryOperatorAnd
	BuiltinBinaryOperatorOr
	BuiltinBinaryOperatorXor
	BuiltinBinaryOperatorShl
	BuiltinBinaryOperatorShr
	BuiltinBinaryOperatorAndNot
	BuiltinBinaryOperatorLAnd
	BuiltinBinaryOperatorEqual
	BuiltinBinaryOperatorNotEqual
	BuiltinBinaryOperatorLess
	BuiltinBinaryOperatorGreater
	BuiltinBinaryOperatorLessEq
	BuiltinBinaryOperatorGreaterEq
	BuiltinBinaryOperatorTilde
	BuiltinBinaryOperatorDoubleTilde
	BuiltinBinaryOperatorTripleTilde
	BuiltinBinaryOperatorDotDot
	BuiltinBinaryOperatorTripleLess
	BuiltinBinaryOperatorTripleGreater
	BuiltinBinaryOperatorDoubleMod
	BuiltinBinaryOperatorLambda
	BuiltinBinaryOperatorSame
	BuiltinBinaryOperatorNotSame
	BuiltinBinaryOperatorInc
	BuiltinBinaryOperatorDec
	BuiltinBinaryOperatorIn
	BuiltinBinaryOperatorAin
	GroupBuiltinBinaryOperatorsEnd

	GroupBuiltinSelfAssignOperatorsBegin
	BuiltinSelfAssignOperatorAdd
	BuiltinSelfAssignOperatorInc
	BuiltinSelfAssignOperatorSub
	BuiltinSelfAssignOperatorDec
	BuiltinSelfAssignOperatorMul
	BuiltinSelfAssignOperatorPow
	BuiltinSelfAssignOperatorQuo
	BuiltinSelfAssignOperatorRem
	BuiltinSelfAssignOperatorAnd
	BuiltinSelfAssignOperatorOr
	BuiltinSelfAssignOperatorXor
	BuiltinSelfAssignOperatorShl
	BuiltinSelfAssignOperatorShr
	BuiltinSelfAssignOperatorTripleLess
	BuiltinSelfAssignOperatorTripleGreater
	BuiltinSelfAssignOperatorDoubleMod
	BuiltinSelfAssignOperatorAndNot
	BuiltinSelfAssignOperatorLOr
	GroupBuiltinSelfAssignOperatorsEnd

	GroupBuiltinUnaryOperatorsBegin
	BuiltinUnaryOperatorNot
	BuiltinUnaryOperatorSub
	BuiltinUnaryOperatorAdd
	BuiltinUnaryOperatorXor
	BuiltinUnaryOperatorInc
	BuiltinUnaryOperatorDec
	GroupBuiltinUnaryOperatorsEnd

	// Meta builtins exposed in the `gad` namespace: gad.parse / gad.parseFile /
	// gad.eval and the StmtsObject / StmtObject AST value types.
	BuiltinParse
	BuiltinParseFile
	BuiltinEval
	BuiltinStmts
	BuiltinStmt
	BuiltinSourceType
	BuiltinSourceFile
	BuiltinEnvType
	// BuiltinIterable is the builtin `iterable` interface: the structural type of
	// values that can be iterated (see IsIterable / Iterabler).
	BuiltinIterable
	// Builtin behavioural interfaces backed by a native predicate (see the
	// respective Go interface): callable, lengther, indexable (IndexGetter),
	// indexAssignable (IndexSetter) and indexDeletable (IndexDeleter).
	BuiltinCallable
	BuiltinLengther
	BuiltinIndexable
	BuiltinIndexAssignable
	BuiltinIndexDeletable
	// BuiltinClassInstance is the builtin `classInstance` interface: an instance of
	// a user-defined class.
	BuiltinClassInstance
	// BuiltinClassType is the builtin `classType` interface: a user-defined class
	// object (calling it yields a classInstance).
	BuiltinClassType
	// BuiltinReadable/BuiltinWritable are the `readable`/`writable` interfaces: any
	// value that can be read from / written to (ReaderFrom/WriterFrom).
	BuiltinReadable
	BuiltinWritable
	// BuiltinNumberTypeUnion is the builtin `number` type union: int|uint|float|decimal.
	BuiltinNumberTypeUnion
	// BuiltinPtr is the `ptr` type of `&x` pointers (see Pointer). Appended here,
	// after every earlier builtin, so existing builtin indexes do not shift.
	BuiltinPtr
	// BuiltinInterfaceSpread is `InterfaceSpread(iface, spread…)`, what an
	// interface with `**Expr` body items compiles to. Appended after every
	// earlier builtin, so existing builtin indexes do not shift.
	BuiltinInterfaceSpread
	// BuiltinInterfaceTypeParams is `InterfaceTypeParams(iface, [T=…])`, what
	// a generic interface's instance compiles to (its `@tparams`). Appended
	// after every earlier builtin, so existing builtin indexes do not shift.
	BuiltinInterfaceTypeParams
	// BuiltinUUID is the type `uuid` — a value and its constructor
	// (`uuid()`, `uuid("…")`). Appended after every earlier builtin, so
	// existing builtin indexes do not shift.
	BuiltinUUID
	// BuiltinInterfaceTypes is `InterfaceTypes(iface, keys, cell…)`, what a
	// declared interface whose field types name itself or a variable of the
	// function declaring it compiles to (InterfaceTypesFunc). Appended after
	// every earlier builtin, so existing builtin indexes do not shift.
	BuiltinInterfaceTypes
	// BuiltinTypeCells is `TypeCells(type, keys, cell…)`, what a structural
	// type (`[]T`, `*T`) whose element types name a variable of the function
	// writing it compiles to (TypeCellsFunc). Appended after every earlier
	// builtin, so existing builtin indexes do not shift.
	BuiltinTypeCells
	// BuiltinContract is `Contract(name, parents, targetIface, metaFactory;
	// meta=…)`, what a `contract NAME { … }` declaration lowers to
	// (NewContractFunc). Appended after every earlier builtin, so existing
	// builtin indexes do not shift.
	BuiltinContract
	// BuiltinSortOrder is `gad.SortOrder`, the enum (asc, desc) of the
	// `sortKeys` printing option (#25). Appended after every earlier builtin,
	// so existing builtin indexes do not shift.
	BuiltinSortOrder
	// BuiltinTypeUnionSpread is `TypeUnionSpread(value, ptrType)`, what a
	// member `*X` of a type union (`type <A | *arr>`) compiles to
	// (TypeUnionSpreadFunc): X's types when it is an array, else the pointer
	// type. Appended after every earlier builtin, so existing builtin indexes
	// do not shift.
	BuiltinTypeUnionSpread
	// BuiltinTypedValue is `:typedValue(v, nullable, T…)`, what a value given
	// to a var or a const declared with a type goes through (TypedValueFunc).
	// Appended after every earlier builtin, so existing builtin indexes do not
	// shift.
	BuiltinTypedValue
	// BuiltinNewValue is `:newValue(…)`, a `new(…)` in the arguments of
	// another: a NewValue, made a value of the type it is given to
	// (NewValueFunc).
	BuiltinNewValue
	// BuiltinEnumBuild is `:enumBuild(enum, recipe, value…)`, what an enum
	// with a `*Parent` or a `**Expr` not known at compile time compiles to
	// (EnumBuildFunc). Appended after every earlier builtin, so existing
	// builtin indexes do not shift.
	BuiltinEnumBuild

	BuiltinEnd_
)

var (
	// lastBuiltinType seeds NewBuiltinType for dynamically-registered types; it
	// must be the last statically-numbered builtin so dynamic types never reuse a
	// static slot.
	lastBuiltinType = BuiltinEnd_ - 1
	// instanceTop is the highest id a Builtins gave one of its own (Set): a
	// type registered after it (NewBuiltinType) takes one above it, never one
	// a Builtins uses.
	instanceTop    BuiltinType
	lastBuiltinMux = sync.Mutex{}
)

// NewBuiltinType is the id of a builtin registered for the process (a type
// or a module's member, in BuiltinObjects): above the builtins of the
// process and those any Builtins gave its own.
func NewBuiltinType() (t BuiltinType) {
	lastBuiltinMux.Lock()
	defer lastBuiltinMux.Unlock()
	if instanceTop > lastBuiltinType {
		lastBuiltinType = instanceTop
	}
	lastBuiltinType++
	t = lastBuiltinType
	return t
}

// BuiltinsMap is list of builtin types, exported for REPL.
var BuiltinsMap = map[string]BuiltinType{
	// @binaryOperator / @selfAssignOperator are exposed as gad.binOp /
	// gad.selfAssignOp (registered in registerGadModule).
	"cast":                   BuiltinCast,
	"copy":                   BuiltinCopy,
	"dcopy":                  BuiltinDeepCopy,
	"repeat":                 BuiltinRepeat,
	"contains":               BuiltinContains,
	"len":                    BuiltinLen,
	"sort":                   BuiltinSort,
	"sortReverse":            BuiltinSortReverse,
	"filter":                 BuiltinFilter,
	"map":                    BuiltinMap,
	"each":                   BuiltinEach,
	"reduce":                 BuiltinReduce,
	"typeName":               BuiltinTypeName,
	"chars":                  BuiltinChars,
	"close":                  BuiltinClose,
	"read":                   BuiltinRead,
	"write":                  BuiltinWrite,
	"print":                  BuiltinPrint,
	"printf":                 BuiltinPrintf,
	"println":                BuiltinPrintln,
	"sprintf":                BuiltinSprintf,
	"stdio":                  BuiltinStdIO,
	"wrap":                   BuiltinWrap,
	"Class":                  BuiltinNewClass,
	"InterfaceSpread":        BuiltinInterfaceSpread,
	"InterfaceTypeParams":    BuiltinInterfaceTypeParams,
	"InterfaceTypes":         BuiltinInterfaceTypes,
	"TypeCells":              BuiltinTypeCells,
	"TypeUnionSpread":        BuiltinTypeUnionSpread,
	"Contract":               BuiltinContract,
	"StaticType":             BuiltinNewStaticType,
	"TypedArrayType":         BuiltinNewTypedArrayType,
	"TypedDictType":          BuiltinNewTypedDictType,
	"TypedKeyValueArrayType": BuiltinNewTypedKVAType,
	"Mixin":                  BuiltinNewMixin,
	"typeof":                 BuiltinTypeOf,
	"addMethod":              BuiltinAddMethod,
	"rawCaller":              BuiltinRawCaller,
	"repr":                   BuiltinRepr,
	"userData":               BuiltinUserData,
	"namedParamTypeCheck":    BuiltinNamedParamTypeCheck,
	"toArray":                BuiltinToArray,

	"is":         BuiltinIs,
	"isError":    BuiltinIsError,
	"isInt":      BuiltinIsInt,
	"isUint":     BuiltinIsUint,
	"isFloat":    BuiltinIsFloat,
	"isChar":     BuiltinIsChar,
	"isBool":     BuiltinIsBool,
	"isStr":      BuiltinIsStr,
	"isRawStr":   BuiltinIsRawStr,
	"isBytes":    BuiltinIsBytes,
	"isDict":     BuiltinIsDict,
	"isSyncDict": BuiltinIsSyncDict,
	"isArray":    BuiltinIsArray,
	"isNil":      BuiltinIsNil,
	"isFunction": BuiltinIsFunction,
	"isCallable": BuiltinIsCallable,
	"isIterable": BuiltinIsIterable,
	"isIterator": BuiltinIsIterator,
	"implements": BuiltinImplements,

	"WrongNumArgumentsError":  BuiltinWrongNumArgumentsError,
	"InvalidOperatorError":    BuiltinInvalidOperatorError,
	"IndexOutOfBoundsError":   BuiltinIndexOutOfBoundsError,
	"NotIterableError":        BuiltinNotIterableError,
	"NotIndexableError":       BuiltinNotIndexableError,
	"NotIndexAssignableError": BuiltinNotIndexAssignableError,
	"NotCallableError":        BuiltinNotCallableError,
	"NotImplementedError":     BuiltinNotImplementedError,
	"ZeroDivisionError":       BuiltinZeroDivisionError,
	"TypeError":               BuiltinTypeError,

	":makeArray":     BuiltinMakeArray,
	":typedValue":    BuiltinTypedValue,
	":enumBuild":     BuiltinEnumBuild,
	":newValue":      BuiltinNewValue,
	":makeArrayRest": BuiltinMakeArrayRest,
	"cap":            BuiltinCap,

	"iterate":         BuiltinIterate,
	"keys":            BuiltinKeys,
	"values":          BuiltinValues,
	"items":           BuiltinItems,
	"collect":         BuiltinCollect,
	"enumerate":       BuiltinEnumerate,
	"iterator":        BuiltinIterator,
	"iterable":        BuiltinIterable,
	"callable":        BuiltinCallable,
	"lengther":        BuiltinLengther,
	"indexable":       BuiltinIndexable,
	"indexAssignable": BuiltinIndexAssignable,
	"indexDeletable":  BuiltinIndexDeletable,
	"classInstance":   BuiltinClassInstance,
	"classType":       BuiltinClassType,
	"readable":        BuiltinReadable,
	"writable":        BuiltinWritable,
	"number":          BuiltinNumberTypeUnion,
	"iteratorInput":   BuiltinIteratorInput,
	"zip":             BuiltinZipIterator,
	"keyValue":        BuiltinKeyValue,
	"keyValueArray":   BuiltinKeyValueArray,

	"vmPushWriter":   BuiltinVMPushWriter,
	"vmPopWriter":    BuiltinVMPopWriter,
	"obstart":        BuiltinOBStart,
	"obend":          BuiltinOBEnd,
	"flush":          BuiltinFlush,
	"DISCARD_WRITER": BuiltinDiscardWriter,

	// Builtin module namespaces and their members are registered in init() via
	// registerBuiltinModule (names like "base64" and "base64.StdEncoding").
}

type StaticBuiltins struct {
	// typesMu guards the copies of the types made on demand (VM.OwnType)
	typesMu sync.Mutex
	// owner is the root VM whose own table this is (VM.OwnObject: made by
	// it, changed by it and its sub-VMs); nil, a table VMs share — never
	// changed
	owner *VM
	// hostShared are the objects a host shares with its VMs in its dicts,
	// arrays, modules (inHostDict), as the table was built
	hostShared map[Object]struct{}
	// source is the shared table an owned one was made of, copies its
	// copies by their originals there (a reference kept from before — l :=
	// len — remapped)
	source   *StaticBuiltins
	copies   map[Object]Object
	builtins *Builtins
	// opMethoded caches the operator builtins as callerMethoded, indexed by
	// BuiltinType, so the binary/self-assign operator fast path avoids a map
	// lookup on every operation. Built once (immutable after Build); operator
	// builtins are *BuiltinFunctionWithMethods, which AddMethod mutates in place,
	// so a cached reference stays valid while HasCallerMethods() reads live state.
	opMethoded []callerMethoded
}

// buildOpMethoded precomputes the operator-builtin callerMethoded slice.
func (b *StaticBuiltins) buildOpMethoded() {
	b.opMethoded = make([]callerMethoded, int(GroupBuiltinUnaryOperatorsEnd)+1)
	for bt := GroupBuiltinBinaryOperatorsBegin; bt <= GroupBuiltinUnaryOperatorsEnd; bt++ {
		if m, ok := b.builtins.Get(bt).(callerMethoded); ok {
			b.opMethoded[bt] = m
		}
	}
}

// OpMethoded returns operator builtin bt as a callerMethoded (or nil) via the
// precomputed slice, falling back to a map lookup if the cache is absent.
func (b *StaticBuiltins) OpMethoded(bt BuiltinType) callerMethoded {
	if b.opMethoded != nil {
		if int(bt) < len(b.opMethoded) {
			return b.opMethoded[bt]
		}
		return nil
	}
	m, _ := b.builtins.Get(bt).(callerMethoded)
	return m
}

func (b *StaticBuiltins) Builtins() *Builtins {
	return b.builtins
}

func (b *StaticBuiltins) Set(name string, obj Object) BuiltinType {
	b.builtins.last++
	b.builtins.NameSet[name] = b.builtins.last
	b.builtins.Objects[b.builtins.last] = obj
	return b.builtins.last
}

func (b *StaticBuiltins) Update(key BuiltinType, value Object) {
	b.builtins.Objects[key] = value
	if int(key) < len(b.builtins.objects) {
		b.builtins.objects[key] = value // keep the read-slice in sync
	}
}

func (b *StaticBuiltins) Call(t BuiltinType, c Call) (Object, error) {
	return b.builtins.Call(t, c)
}

func (b *StaticBuiltins) Caller(t BuiltinType) CallerObject {
	return b.builtins.Caller(t)
}

func (b *StaticBuiltins) Invoker(t BuiltinType, c Call) func() (Object, error) {
	return b.builtins.Invoker(t, c)
}

func (b *StaticBuiltins) ArgsInvoker(t BuiltinType, c Call) func(arg ...Object) (Object, error) {
	return b.builtins.ArgsInvoker(t, c)
}

func (b *StaticBuiltins) Get(t BuiltinType) Object {
	return b.builtins.Get(t)
}

type BuiltinsNameSet map[string]BuiltinType

type Builtins struct {
	Objects BuiltinObjectsMap
	NameSet BuiltinsNameSet
	last    BuiltinType
	// own: Objects and NameSet are its own (copied of the process's at its
	// first Set), never the process's written
	// objects is a slice mirror of Objects indexed by BuiltinType, covering the
	// core builtins registered by Build time. It is a read cache so hot lookups
	// (Get / GetSymbolValue ScopeBuiltin / ResolveType) avoid map hashing; the
	// map stays authoritative and user builtins added later fall back to it.
	objects []Object
	own     bool
	// typeCopies are a built table's copies of the process's types a program
	// added methods to (OwnType), by their origins
	typeCopies map[*Type]*Type
}

// buildObjectsSlice fills the objects read-slice from the Objects map.
func (b *Builtins) buildObjectsSlice() {
	b.objects = make([]Object, int(b.last)+1)
	for k, v := range b.Objects {
		if int(k) < len(b.objects) {
			b.objects[k] = v
		}
	}
}

// NewBuiltins are the builtins of the process, to add to (Set): its first
// Set copies them (the process's never written). It takes no id of the
// process — made for each VM or each render, it never wears them out (a
// BuiltinType is 16 bits) —: the ids it gives follow the builtins of the
// process, the same for the same Sets (a program compiled with one runs
// with another made alike).
func NewBuiltins() *Builtins {
	lastBuiltinMux.Lock()
	last := lastBuiltinType
	lastBuiltinMux.Unlock()
	return &Builtins{Objects: BuiltinObjects, NameSet: BuiltinsMap, last: last}
}

func (b *Builtins) SetType(typ ObjectType) *Builtins {
	return b.Set(typ.Name(), typ)
}

func (b *Builtins) Set(name string, obj Object) *Builtins {
	if !b.own {
		newObjects := make(BuiltinObjectsMap, len(b.Objects))
		newMap := make(BuiltinsNameSet, len(b.Objects))
		for t, o := range b.Objects {
			newObjects[t] = o
		}
		for name, t := range b.NameSet {
			newMap[name] = t
		}
		b.Objects = newObjects
		b.NameSet = newMap
		b.own = true
	}
	b.last++
	lastBuiltinMux.Lock()
	if b.last > instanceTop {
		instanceTop = b.last
	}
	lastBuiltinMux.Unlock()
	b.NameSet[name] = b.last
	b.Objects[b.last] = obj
	return b
}

// Reserve gives the builtin name an id of b whose object each VM is given
// (StaticBuiltins.With): a builtin of the VM's context — what a host binds
// to a run (its table, its request) —, compiled by its id as any other.
// Until it is given, it fails telling so.
func (b *Builtins) Reserve(name string) BuiltinType {
	b.Set(name, &ReservedBuiltin{name: name})
	return b.NameSet[name]
}

func (b *Builtins) Call(t BuiltinType, c Call) (Object, error) {
	return DoCall(b.Objects[t].(CallerObject), c)
}

func (b *Builtins) Caller(t BuiltinType) CallerObject {
	return b.Objects[t].(CallerObject)
}

func (b *Builtins) Invoker(t BuiltinType, c Call) func() (Object, error) {
	caller := b.Objects[t].(CallerObject)
	return func() (Object, error) {
		return caller.Call(c)
	}
}

func (b *Builtins) ArgsInvoker(t BuiltinType, c Call) func(arg ...Object) (Object, error) {
	caller := b.Objects[t].(CallerObject)
	c.Args = Args{nil}
	return func(arg ...Object) (Object, error) {
		c.Args[0] = arg
		return DoCall(caller, c)
	}
}

func (b *Builtins) Get(t BuiltinType) Object {
	if int(t) < len(b.objects) {
		return b.objects[t]
	}
	return b.Objects[t]
}

func (b *Builtins) AppendMap(m map[string]Object) {
	for name, o := range m {
		b.Set(name, o)
	}
}

// With is a copy of b whose reserved builtins (Builtins.Reserve) are objs —
// a VM's context: given to NewVM, the VMs it forks have it too —; an id not
// reserved is an error (a native builtin, or another of the host, never
// replaced). It is a Build of b's builtins with objs: its objects with
// methods its own, copied deep (as costly as a Build: made for each
// context).
func (b *StaticBuiltins) With(objs map[BuiltinType]Object) (*StaticBuiltins, error) {
	tb := b.builtins
	for t := range objs {
		if _, ok := tb.Get(t).(*ReservedBuiltin); !ok {
			return nil, fmt.Errorf("builtin %d is not reserved: its object is not a VM's to give", t)
		}
	}
	src := make(BuiltinObjectsMap, len(tb.Objects))
	for t, o := range tb.Objects {
		src[t] = o
	}
	for t, o := range objs {
		src[t] = o
	}
	// built as Build does: the objects with methods copied deep (a method a
	// context's program adds — met — never another context's), the
	// operators' cache of the copy; what the host shared as b was built
	// kept
	out := (&Builtins{Objects: src, NameSet: tb.NameSet, last: tb.last, own: true}).Build()
	out.inheritShared(b)
	return out, nil
}

// WithNames is With of the reserved builtins by their names.
func (b *StaticBuiltins) WithNames(objs map[string]Object) (*StaticBuiltins, error) {
	byID := make(map[BuiltinType]Object, len(objs))
	for name, o := range objs {
		t, ok := b.builtins.NameSet[name]
		if !ok {
			return nil, fmt.Errorf("no builtin %q", name)
		}
		byID[t] = o
	}
	return b.With(byID)
}

// TReservedBuiltin is the type of a builtin reserved and not given.
var TReservedBuiltin = NewType("reservedBuiltin")

// ReservedBuiltin is a builtin reserved (Builtins.Reserve) whose object the
// VM was not given (StaticBuiltins.With): read, called or indexed, an error
// telling so.
type ReservedBuiltin struct {
	ObjectImpl
	name string
}

// Name is the name of the builtin reserved.
func (r *ReservedBuiltin) Name() string { return r.name }

var (
	_ CallerObject = (*ReservedBuiltin)(nil)
	_ IndexGetter  = (*ReservedBuiltin)(nil)
)

func (r *ReservedBuiltin) err() error {
	return fmt.Errorf("builtin %s: not given to this VM (StaticBuiltins.With)", r.name)
}

func (r *ReservedBuiltin) Type() ObjectType { return TReservedBuiltin }

func (r *ReservedBuiltin) ToString() string { return "<reserved builtin " + r.name + ">" }

func (r *ReservedBuiltin) Equal(o Object) bool { return o == Object(r) }

func (r *ReservedBuiltin) Call(Call) (Object, error) { return nil, r.err() }

func (r *ReservedBuiltin) IndexGet(*VM, Object) (Object, error) { return nil, r.err() }

// buildMu serialises Build: the copy reads (and fills, the first time)
// caches of the objects it copies, shared by every Build (their params'
// types, a builtin type's id).
var buildMu sync.Mutex

// Build is a copy of b for a VM (StaticBuiltins): the table of the ids as it
// is — what the compiled code reads them by —, the objects with methods
// copied deep (a method a program adds — met — stays in its copy).
func (b *Builtins) Build() (s *StaticBuiltins) {
	s, _ = b.buildWithCopies()
	return s
}

// buildWithCopies is Build, and the copies of the objects with methods by
// their originals (a VM's private table: its targets remapped).
func (b *Builtins) buildWithCopies() (s *StaticBuiltins, copies map[Object]Object) {
	buildMu.Lock()
	defer buildMu.Unlock()
	objs, copies := b.Objects.buildCopies()
	s = &StaticBuiltins{
		builtins: &Builtins{
			Objects: objs,
		},
	}
	s.builtins.NameSet = make(map[string]BuiltinType, len(b.NameSet))
	for k, v := range b.NameSet {
		s.builtins.NameSet[k] = v
	}
	s.builtins.last = b.last
	s.builtins.buildObjectsSlice()
	// its copies of the process's types (made by a VM: OwnType), by their
	// origins
	for _, o := range s.builtins.Objects {
		if t, ok := o.(*Type); ok && t.origin != nil {
			if s.builtins.typeCopies == nil {
				s.builtins.typeCopies = map[*Type]*Type{}
			}
			s.builtins.typeCopies[t.origin] = t
		}
	}
	s.buildOpMethoded()
	s.hostShared = hostSharedOf(s.builtins.Objects)
	return s, copies
}

type BuiltinObjectsMap map[BuiltinType]Object

func (m BuiltinObjectsMap) AddMethod(typ BuiltinType, method ...TypedCallerObjectWithParamTypes) {
	m[typ] = AddMethod(m[typ], method...)
}

// buildCopies is the objects of m built for a copy (Build: each with
// buildValue, a module's namespace given its members' copies), and the
// copies of the objects with methods by their originals.
func (m BuiltinObjectsMap) buildCopies() (BuiltinObjectsMap, map[Object]Object) {
	cp := make(BuiltinObjectsMap, len(m))
	// the copies of the objects with methods, by their originals: a module's
	// namespace (time) given its members' copies
	copies := map[Object]Object{}
	for key, value := range m {
		v := buildValue(key, value)
		cp[key] = v
		switch value.(type) {
		case *BuiltinObjType, *BuiltinFunctionWithMethods, *Func, *Type, *BuiltinFunction, *Function:
			// what the copy has in its place (a copy, a Func made of it)
			if v != value {
				copies[value] = v
			}
		}
	}
	for key, value := range cp {
		switch d := value.(type) {
		case StdModuleData:
			cp[key] = d.withCopies(copies)
		case *StdModuleData:
			c := d.withCopies(copies)
			cp[key] = &c
		case Dict:
			// a namespace of the process's (gad) is the copy's own, its
			// members the copies; a dict a host Set is its own, shared with
			// its VMs on purpose (its programs fill it for it to read) — its
			// members never changed by a VM (OwnObject, OwnType)
			if isProcessKey(key) {
				cp[key] = dictWithCopies(d, copies)
			}
		}
	}
	return cp, copies
}

// buildValue is the object of the builtin key in a copy (Build, With): a
// native one with methods copied, a callable one made a Func (methods may be
// added to it), a reserved one as it is.
func buildValue(key BuiltinType, value Object) Object {
	switch t := value.(type) {
	case *ReservedBuiltin:
		return value
	case *Type:
		if t.origin != nil {
			// a copy of a process's type (VM.OwnType): copied again, the type
			// still
			c := t.Copy().(*Type)
			c.origin = t.origin
			return c
		}
	}
	if Callable(value) {
		switch t := value.(type) {
		case *BuiltinFunctionWithMethods:
			// its methods its copy's (a native's, a module's, a host's)
			value = t.Copy()
		case *BuiltinObjType:
			// its id pinned once — never written by each Build (the
			// same object read by other runs)
			if t.builtinType != key {
				t.builtinType = key
			}
			// its methods its copy's — a native's, a module's (time.Time), a
			// host's: a type is told by its id (Equal, the methods' keys),
			// never by its pointer
			value = t.Copy().(*BuiltinObjType)
		case *BuiltinFunction:
			if !t.AcceptMethodsDisabled {
				value = AddMethod(value)
			}
		case *Func:
			// its methods its copy's
			value = t.Copy()
		case MethodCaller:
		case *Function:
			f := NewFunc(t.Name(), t.Module)
			if t.Header == nil {
				f.defaul = t
			} else {
				f.AddMethodByTypes(nil, t.ParamTypes(), f, false, nil)
			}
		default:
			if cma, _ := value.(CanCallerObjectMethodsEnabler); cma == nil || !cma.MethodsDisabled() {
				if cwm, _ := value.(*Func); cwm == nil {
					var module *ModuleSpec
					switch t := value.(type) {
					case ModuleGetter:
						module = t.GetModule()
					}

					f := NewFunc(value.ToString(), module)

					_ = SplitCaller(nil, value, func(co CallerObject, types ParamsTypes) error {
						if types == nil {
							f.defaul = co
						} else {
							_ = f.AddMethodByTypes(nil, types, co, false, nil)
						}
						return nil
					}, func(co CallerObject) error {
						f.defaul = co
						return nil
					})
					value = f
				}
			}
		}
	}
	return value
}

func (m BuiltinObjectsMap) Append(obj ...Object) BuiltinObjectsMap {
	var (
		cp  = make(BuiltinObjectsMap, len(m))
		max BuiltinType
	)

	for t, obj := range m {
		cp[t] = obj
		if t > max {
			max = t
		}
	}
	for i, object := range obj {
		cp[max+BuiltinType(i)] = object
	}
	return cp
}

// BuiltinObjects is list of builtins, exported for REPL.
var BuiltinObjects = BuiltinObjectsMap{
	// :makeArray is a private builtin function to help destructuring array assignments
	BuiltinMakeArray: &BuiltinFunction{
		FuncName:              ":makeArray",
		Value:                 funcPiOROe(BuiltinMakeArrayFunc),
		AcceptMethodsDisabled: true,
	},
	// :makeArrayRest is a private builtin helping destructuring array
	// assignments with a trailing `*rest` target: it returns an array of n+1
	// elements — the first n are the source's elements (padded with nil) and the
	// last is the remaining elements as a fresh array (empty when the source has
	// n or fewer elements).
	BuiltinMakeArrayRest: &BuiltinFunction{
		FuncName:              ":makeArrayRest",
		Value:                 funcPiOROe(BuiltinMakeArrayRestFunc),
		AcceptMethodsDisabled: true,
	},
	BuiltinBinaryOperator: &BuiltinFunction{
		FuncName: "binOp",
		Value:    BuiltinBinaryOperatorFunc,
	},
	BuiltinSelfAssignOperator: &BuiltinFunction{
		FuncName: "selfAssignOp",
		Value:    BuiltinSelfAssignOperatorFunc,
	},
	BuiltinUnaryOperator: &BuiltinFunction{
		FuncName: "unOp",
		Value:    BuiltinUnaryOperatorFunc,
	},
	BuiltinEnter: &BuiltinFunction{
		FuncName: "enter",
		Value:    BuiltinEnterFunc,
	},
	BuiltinExit: &BuiltinFunction{
		FuncName: "exit",
		Value:    BuiltinExitFunc,
	},
	BuiltinCast: &BuiltinFunction{
		FuncName: "cast",
		Value:    BuiltinCastFunc,
	},
	BuiltinChars: &BuiltinFunction{
		FuncName: "chars",
		Value:    funcPOROe(BuiltinCharsFunc),
	},
	BuiltinCopy: &BuiltinFunction{
		FuncName: "copy",
		Value:    BuiltinCopyFunc,
	},
	BuiltinDeepCopy: &BuiltinFunction{
		FuncName: "dcopy",
		Value:    BuiltinDeepCopyFunc,
	},
	BuiltinRepeat: &BuiltinFunction{
		FuncName: "repeat",
		Value:    chargedRepeat(funcPOiROe(BuiltinRepeatFunc)),
	},
	BuiltinContains: &BuiltinFunction{
		FuncName: "contains",
		Value:    funcPOOROe(BuiltinContainsFunc),
	},
	BuiltinLen: &BuiltinFunction{
		FuncName: "len",
		Value:    BuiltinLenFunc,
		Header: NewFunctionHeader().
			WithParams(func(np func(name string) *ParamBuilder) {
				np("val").Usage("The value")
			}).
			WithNamedParams(func(np func(name string) *NamedParamBuilder) {
				np("check").
					Type(TFlag).
					Usage("When Yes and value not implements LengthGetter interface return error ErrNotLengther, otherwise return 0.")
			}),
	},
	BuiltinCap: &BuiltinFunction{
		FuncName: "cap",
		Value:    funcPORO(BuiltinCapFunc),
	},
	BuiltinSort: &BuiltinFunction{
		FuncName: "sort",
		Value:    funcPpVM_OCo_less_ROe(BuiltinSortFunc),
	},
	BuiltinSortReverse: &BuiltinFunction{
		FuncName: "sortReverse",
		Value:    funcPpVM_OCo_less_ROe(BuiltinSortReverseFunc),
	},
	BuiltinTypeName: &BuiltinFunction{
		FuncName:              "typeName",
		Value:                 funcPORO(BuiltinTypeNameFunc),
		AcceptMethodsDisabled: true,
	},
	BuiltinPrint: &BuiltinFunction{
		FuncName: "print",
		Value:    BuiltinPrintFunc,
	},
	BuiltinPrintf: &BuiltinFunction{
		FuncName: "printf",
		Value:    BuiltinPrintfFunc,
	},
	BuiltinPrintln: &BuiltinFunction{
		FuncName: "println",
		Value:    BuiltinPrintlnFunc,
	},
	BuiltinSprintf: &BuiltinFunction{
		FuncName:              "sprintf",
		Value:                 BuiltinSprintfFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinRepr: &BuiltinFunction{
		FuncName: "repr",
		Value:    BuiltinReprFunc,
	},
	BuiltinNamedParamTypeCheck: &BuiltinFunction{
		FuncName:              "namedParamTypeCheck",
		Value:                 BuiltinNamedParamTypeCheckFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinIs: &BuiltinFunction{
		FuncName:              "is",
		Value:                 BuiltinIsFunc,
		AcceptMethodsDisabled: true,
		Usage:                 ``,
	},
	BuiltinIsError: &BuiltinFunction{
		FuncName:              "isError",
		Value:                 BuiltinIsErrorFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinIsInt: &BuiltinFunction{
		FuncName:              "isInt",
		Value:                 funcPORO(BuiltinIsIntFunc),
		AcceptMethodsDisabled: true,
	},
	BuiltinIsUint: &BuiltinFunction{
		FuncName:              "isUint",
		Value:                 funcPORO(BuiltinIsUintFunc),
		AcceptMethodsDisabled: true,
	},
	BuiltinIsFloat: &BuiltinFunction{
		FuncName:              "isFloat",
		Value:                 funcPORO(BuiltinIsFloatFunc),
		AcceptMethodsDisabled: true,
	},
	BuiltinIsChar: &BuiltinFunction{
		FuncName:              "isChar",
		Value:                 funcPORO(BuiltinIsCharFunc),
		AcceptMethodsDisabled: true,
	},
	BuiltinIsBool: &BuiltinFunction{
		FuncName:              "isBool",
		Value:                 funcPORO(BuiltinIsBoolFunc),
		AcceptMethodsDisabled: true,
	},
	BuiltinIsStr: &BuiltinFunction{
		FuncName:              "isStr",
		Value:                 funcPORO(BuiltinIsStrFunc),
		AcceptMethodsDisabled: true,
	},
	BuiltinIsRawStr: &BuiltinFunction{
		FuncName:              "isRawStr",
		Value:                 funcPORO(BuiltinIsRawStrFunc),
		AcceptMethodsDisabled: true,
	},
	BuiltinIsBytes: &BuiltinFunction{
		FuncName:              "isBytes",
		Value:                 funcPORO(BuiltinIsBytesFunc),
		AcceptMethodsDisabled: true,
	},
	BuiltinIsDict: &BuiltinFunction{
		FuncName:              "isDict",
		Value:                 funcPORO(BuiltinIsDictFunc),
		AcceptMethodsDisabled: true,
	},
	BuiltinIsSyncDict: &BuiltinFunction{
		FuncName:              "isSyncDict",
		Value:                 funcPORO(BuiltinIsSyncDictFunc),
		AcceptMethodsDisabled: true,
	},
	BuiltinIsArray: &BuiltinFunction{
		FuncName:              "isArray",
		Value:                 funcPORO(BuiltinIsArrayFunc),
		AcceptMethodsDisabled: true,
	},
	BuiltinIsNil: &BuiltinFunction{
		FuncName:              "isNil",
		Value:                 funcPORO(BuiltinIsNilFunc),
		AcceptMethodsDisabled: true,
	},
	BuiltinIsFunction: &BuiltinFunction{
		FuncName:              "isFunction",
		Value:                 funcPORO(BuiltinIsFunctionFunc),
		AcceptMethodsDisabled: true,
	},
	BuiltinIsCallable: &BuiltinFunction{
		FuncName: "isCallable",
		Value:    funcPORO(BuiltinIsCallableFunc),
	},
	BuiltinIsIterable: &BuiltinFunction{
		FuncName: "isIterable",
		Value:    funcPpVM_ORO(BuiltinIsIterableFunc),
	},
	BuiltinIsIterator: &BuiltinFunction{
		FuncName: "isIterator",
		Value:    funcPORO(BuiltinIsIteratorFunc),
	},
	BuiltinImplements: &BuiltinFunction{
		FuncName: "implements",
		Value:    BuiltinImplementsFunc,
	},
	BuiltinStdIO: &BuiltinFunction{
		FuncName: "stdio",
		Value:    BuiltinStdIOFunc,
	},
	BuiltinWrap: &BuiltinFunction{
		FuncName: "wrap",
		Value:    BuiltinWrapFunc,
	},
	BuiltinInterfaceSpread: &BuiltinFunction{
		FuncName:              "InterfaceSpread",
		Value:                 InterfaceSpreadFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinInterfaceTypeParams: &BuiltinFunction{
		FuncName:              "InterfaceTypeParams",
		Value:                 InterfaceTypeParamsFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinInterfaceTypes: &BuiltinFunction{
		FuncName:              "InterfaceTypes",
		Value:                 InterfaceTypesFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinTypeCells: &BuiltinFunction{
		FuncName:              "TypeCells",
		Value:                 TypeCellsFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinEnumBuild: &BuiltinFunction{
		FuncName:              ":enumBuild",
		Value:                 EnumBuildFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinTypeUnionSpread: &BuiltinFunction{
		FuncName:              "TypeUnionSpread",
		Value:                 TypeUnionSpreadFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinTypedValue: &BuiltinFunction{
		FuncName:              ":typedValue",
		Value:                 TypedValueFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinNewValue: &BuiltinFunction{
		FuncName:              ":newValue",
		Value:                 NewValueFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinContract: &BuiltinFunction{
		FuncName:              "Contract",
		Value:                 NewContractFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinNewClass: &BuiltinFunction{
		FuncName:              "Class",
		Value:                 NewClassFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinNewMixin: &BuiltinFunction{
		FuncName:              "Mixin",
		Value:                 NewMixinFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinNewStaticType: &BuiltinFunction{
		FuncName:              "StaticType",
		Value:                 NewStaticTypeFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinNewTypedArrayType: &BuiltinFunction{
		FuncName:              "TypedArrayType",
		Value:                 NewTypedArrayTypeFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinTypeOf: &BuiltinFunction{
		FuncName:              "typeof",
		Value:                 BuiltinTypeOfFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinAddMethod: &BuiltinFunction{
		FuncName:              "addMethod",
		Value:                 BuiltinAddMethodFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinMethodFromArgs: &BuiltinFunction{
		FuncName:              "methodFromArgs",
		Value:                 BuiltinMethodFromArgsFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinRawCaller: &BuiltinFunction{
		FuncName:              "rawCaller",
		Value:                 BuiltinRawCallerFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinVMPushWriter: &BuiltinFunction{
		FuncName:              "vmPushWriter",
		Value:                 BuiltinPushWriterFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinVMPopWriter: &BuiltinFunction{
		FuncName: "vmPopWriter",
		Value:    BuiltinPopWriterFunc,
	},
	BuiltinOBStart: &BuiltinFunction{
		FuncName:              "obstart",
		Value:                 BuiltinOBStartFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinOBEnd: &BuiltinFunction{
		FuncName:              "obend",
		Value:                 BuiltinOBEndFunc,
		AcceptMethodsDisabled: true,
	},
	BuiltinFlush: &BuiltinFunction{
		FuncName: "flush",
		Value:    BuiltinFlushFunc,
	},
	BuiltinUserData: &BuiltinFunction{
		FuncName: "userData",
		Value:    BuiltinUserDataFunc,
	},
	BuiltinClose: &BuiltinFunction{
		FuncName: "close",
		Value:    BuiltinCloseFunc,
	},
	BuiltinWrongNumArgumentsError:  ErrWrongNumArguments,
	BuiltinInvalidOperatorError:    ErrInvalidOperator,
	BuiltinIndexOutOfBoundsError:   ErrIndexOutOfBounds,
	BuiltinNotIterableError:        ErrNotIterable,
	BuiltinNotIndexableError:       ErrNotIndexable,
	BuiltinNotIndexAssignableError: ErrNotIndexAssignable,
	BuiltinNotCallableError:        ErrNotCallable,
	BuiltinNotImplementedError:     ErrNotImplemented,
	BuiltinZeroDivisionError:       ErrZeroDivision,
	BuiltinTypeError:               ErrType,

	BuiltinDiscardWriter: DiscardWriter,
}

// registerBuiltinModule registers a stdlib module namespace as a builtin: the
// dict itself under modType/name, and every member under the qualified builtin
// name `name.member`. Members are registered in sorted key order so the
// assigned builtin indices are deterministic (stable across runs for serialized
// bytecode).
func registerBuiltinModule(modType BuiltinType, spec *ModuleSpec, d StdModuleData) {
	name := spec.Name
	BuiltinsMap[name] = modType
	BuiltinObjects[modType] = d

	members := d.merged()
	keys := make([]string, 0, len(members))
	for k := range members {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	// a type exported under two names (an alias: time.Time and time.Type) is
	// one builtin: the second name takes the builtinType of the first, so the
	// type keeps a single identity — two would leave the methods registered
	// against one unfound when the type is looked up by the other
	types := map[*BuiltinObjType]BuiltinType{}
	for _, k := range keys {
		var t BuiltinType
		// Tie each callable member back to its module spec.
		switch m := members[k].(type) {
		case *BuiltinFunction:
			t = NewBuiltinType()
			m.Module = spec
		case *BuiltinFunctionWithMethods:
			t = NewBuiltinType()
			m.Module = spec
		case *BuiltinObjType:
			if prev, ok := types[m]; ok {
				t = prev
				break
			}
			t = NewBuiltinType()
			types[m] = t
			m.Module = spec
			// Pin the type's builtinType now so its identity (used as the method
			// table key, see Methods.get) is stable before any init registers
			// methods against it and before StaticBuiltins.build runs.
			m.builtinType = t
		default:
			t = NewBuiltinType()
		}
		BuiltinsMap[name+"."+k] = t
		BuiltinObjects[t] = members[k]
	}
}

func init() {
	// initialization prevent cycle for BuiltinObjects

	// Builtin module namespaces (registered here so their package-level dicts are
	// fully initialized first). Each member is also registered as a qualified
	// builtin `module.NAME` so the compiler can resolve `module.NAME` to a single
	// OpGetBuiltin instead of indexing the namespace dict.
	registerBuiltinModule(BuiltinModuleBase64, base64ModuleSpec, Base64Module())
	registerBuiltinModule(BuiltinModuleStrings, stringsModuleSpec, newStringsModule())
	registerBuiltinModule(BuiltinModuleTime, TimeModuleSpec, newTimeModule())
	registerBuiltinModule(BuiltinModuleFmt, fmtModuleSpec, newFmtModule())
	registerBuiltinModule(BuiltinModuleReflect, reflectModuleSpec, newReflectModule())

	BuiltinObjects[BuiltinRead] = &BuiltinFunction{
		FuncName: "read",
		Value:    BuiltinReadFunc,
	}
	BuiltinObjects[BuiltinWrite] = &BuiltinFunction{
		FuncName: "write",
		Value:    BuiltinWriteFunc,
	}
	BuiltinObjects[BuiltinFilter] = &BuiltinFunction{
		FuncName: "filter",
		Value:    BuiltinFilterFunc,
	}
	BuiltinObjects[BuiltinMap] = &BuiltinFunction{
		FuncName: "map",
		Value:    BuiltinMapFunc,
	}
	BuiltinObjects[BuiltinEach] = &BuiltinFunction{
		FuncName: "each",
		Value:    BuiltinEachFunc,
	}
	BuiltinObjects[BuiltinReduce] = &BuiltinFunction{
		FuncName: "reduce",
		Value:    BuiltinReduceFunc,
	}
	BuiltinObjects[BuiltinEach] = &BuiltinFunction{
		FuncName: "each",
		Value:    BuiltinEachFunc,
	}

	BuiltinObjects[BuiltinIterate] = &BuiltinFunction{
		FuncName: "iterate",
		Value:    BuiltinIterateFunc,
	}
	BuiltinObjects[BuiltinKeys] = &BuiltinFunction{
		FuncName: "keys",
		Value:    BuiltinKeysFunc,
	}
	BuiltinObjects[BuiltinValues] = &BuiltinFunction{
		FuncName: "values",
		Value:    BuiltinValuesFunc,
	}
	BuiltinObjects[BuiltinItems] = &BuiltinFunction{
		FuncName: "items",
		Value:    BuiltinItemsFunc,
	}
	BuiltinObjects[BuiltinCollect] = &BuiltinFunction{
		FuncName: "collect",
		Value:    BuiltinCollectFunc,
	}
	BuiltinObjects[BuiltinEnumerate] = &BuiltinFunction{
		FuncName: "enumerate",
		Value:    BuiltinEnumerateFunc,
	}
	BuiltinObjects[BuiltinIterator] = TIterator
	BuiltinObjects[BuiltinIterable] = IterableInterface
	BuiltinObjects[BuiltinCallable] = CallableInterface
	BuiltinObjects[BuiltinLengther] = LengtherInterface
	BuiltinObjects[BuiltinIndexable] = IndexableInterface
	BuiltinObjects[BuiltinIndexAssignable] = IndexAssignableInterface
	BuiltinObjects[BuiltinIndexDeletable] = IndexDeletableInterface
	BuiltinObjects[BuiltinClassInstance] = ClassInstanceInterface
	BuiltinObjects[BuiltinClassType] = ClassTypeInterface
	BuiltinObjects[BuiltinReadable] = ReadableInterface
	BuiltinObjects[BuiltinWritable] = WritableInterface
	BuiltinObjects[BuiltinNumberTypeUnion] = newNumberTypeUnion()
	BuiltinObjects[BuiltinZipIterator] = TZipIterator
	BuiltinObjects[BuiltinIteratorInput] = &BuiltinFunction{
		FuncName: "iteratorInput",
		Value:    funcPORO(BuiltinIteratorInputFunc),
	}
	BuiltinObjects[BuiltinToArray] = &BuiltinFunction{
		FuncName: "toArray",
		Value:    BuiltinToArrayFunc,
	}
}

// functions to generate with mkcallable

// builtin delete
//
//gad:callable func(o Object, k string) (err error)

// builtin copy, dcopy, len, error, typeName, bool, string, isInt, isUint
// isFloat, isChar, isBool, isString, isBytes, isMap, isSyncMap, isArray
// isNil, isFunction, isCallable, isIterable
//
//gad:callable func(o Object) (ret Object)

// builtin repeat
//
//gad:callable func(o Object, n int) (ret Object, err error)

// builtin array
//
//gad:callable func(n int, o Object) (ret Object, err error)

// builtin contains
//
//gad:callable func(o Object, v Object) (ret Object, err error)

// builtin sort, sortReverse, int, uint, float, char, chars
//
//gad:callable func(o Object) (ret Object, err error)

// builtin int
//
//gad:callable func(v int64) (ret Object)

// builtin uint
//
//gad:callable func(v uint64) (ret Object)

// builtin float
//
//gad:callable func(v float64) (ret Object)

// builtin addMethod
//
//gad:callable func(o CallerObject, argsType Array, handler CallerObject, override=bool) (err error)

// builtin addMethod
//
//gad:callable func(vm *VM, o CallerObject, handler CallerObject, override=bool) (err error)

// builtin sort, sortReverse
//
//gad:callable func(vm *VM, v Object, less=CallerObject) (ret Object, err error)

// builtin decimal
//
//gad:callable func(vm *VM, v Object) (ret Object, err error)

// builtin isIterable
//
//gad:callable func(vm *VM, v Object) (ret Object)

var (
	processObjectsOnce sync.Once
	processObjects     map[Object]struct{}
	// processTable is BuiltinObjects, set by init (IsProcessObject, read by
	// addMethod, one of them: no cycle of their initialisation)
	processTable *BuiltinObjectsMap
)

func init() { processTable = &BuiltinObjects }

// IsProcessObject says o is an object of the process's builtins — of
// BuiltinObjects, or a member of a namespace of them (gad.Class) — not a VM's
// copy (Build): what a VM's program never changes (a method added to it would
// be every VM's). The set is made at its first use (after the inits).
func IsProcessObject(o Object) bool {
	processObjectsOnce.Do(func() {
		processObjects = map[Object]struct{}{}
		add := func(v Object) {
			switch v.(type) {
			case *BuiltinObjType, *Type, *BuiltinFunctionWithMethods, *Func, *BuiltinFunction, *Function:
				processObjects[v] = struct{}{}
			}
		}
		addDict := func(d Dict) {
			for _, m := range d {
				add(m)
			}
		}
		for _, v := range *processTable {
			add(v)
			switch d := v.(type) {
			case Dict:
				addDict(d)
			case StdModuleData:
				addDict(d.Vars)
				addDict(d.Consts)
				addDict(d.Funcs)
			case *StdModuleData:
				addDict(d.Vars)
				addDict(d.Consts)
				addDict(d.Funcs)
			}
		}
	})
	switch o.(type) {
	case *BuiltinObjType, *Type, *BuiltinFunctionWithMethods, *Func, *BuiltinFunction, *Function:
		_, ok := processObjects[o]
		return ok
	}
	return false
}

// typeCopy is b's copy of the type t is (VM.OwnType), or nil.
func (b *StaticBuiltins) typeCopy(t *Type) *Type {
	b.typesMu.Lock()
	defer b.typesMu.Unlock()
	return b.builtins.typeCopies[t.root()]
}

// owns says t is b's own copy of a type (VM.OwnType, Build).
func (b *StaticBuiltins) owns(t *Type) bool {
	return b.owner != nil && t.origin != nil && b.typeCopy(t) == t
}

// private is a copy of b for the root VM owner (VM.OwnObject): a Build of
// it — its objects with methods copied deep, its namespaces with their
// copies, its operators' cache its own, its copies of types copied again
// (their origins kept) —, and the copies by their originals in b (the
// targets of a change remapped). b, shared, is never changed.
func (b *StaticBuiltins) private(owner *VM) (*StaticBuiltins, map[Object]Object) {
	tb := b.builtins
	b.typesMu.Lock()
	objs := make(BuiltinObjectsMap, len(tb.Objects))
	for t, o := range tb.Objects {
		objs[t] = o
	}
	b.typesMu.Unlock()
	s, copies := (&Builtins{Objects: objs, NameSet: tb.NameSet, last: tb.last, own: true}).buildWithCopies()
	s.owner = owner
	s.source, s.copies = b, copies
	// what the host shared as the shared table was built — never what its
	// containers hold now (a program may have taken things out of them) —,
	// with what they hold now
	s.inheritShared(b)
	if s.builtins.typeCopies == nil {
		s.builtins.typeCopies = map[*Type]*Type{}
	}
	return s, copies
}

// holdsObject says b holds o: in a slot, or as a member of a namespace.
func (b *StaticBuiltins) holdsObject(o Object) bool {
	switch o.(type) {
	case *BuiltinObjType, *BuiltinFunctionWithMethods, *Func, *Type, *BuiltinFunction, *Function:
	default:
		return false
	}
	in := func(d Dict) bool {
		for _, x := range d {
			if x == o {
				return true
			}
		}
		return false
	}
	for k, x := range b.builtins.Objects {
		if x == o {
			return true
		}
		switch d := x.(type) {
		case Dict:
			if isProcessKey(k) && in(d) {
				return true
			}
		case StdModuleData:
			if in(d.Vars) || in(d.Consts) || in(d.Funcs) {
				return true
			}
		case *StdModuleData:
			if in(d.Vars) || in(d.Consts) || in(d.Funcs) {
				return true
			}
		}
	}
	return false
}

// holds says b holds the type t (or its origin r): in a slot, or as a member
// of one of its namespaces.
func (b *StaticBuiltins) holds(t, r *Type) bool {
	in := func(d Dict) bool {
		for _, x := range d {
			if x == Object(t) || x == Object(r) {
				return true
			}
		}
		return false
	}
	for k, o := range b.builtins.Objects {
		switch x := o.(type) {
		case *Type:
			if x == t || x == r {
				return true
			}
		case Dict:
			// a host's dict: shared, never the VM's to change
			if isProcessKey(k) && in(x) {
				return true
			}
		case StdModuleData:
			if in(x.Vars) || in(x.Consts) || in(x.Funcs) {
				return true
			}
		case *StdModuleData:
			if in(x.Vars) || in(x.Consts) || in(x.Funcs) {
				return true
			}
		}
	}
	return false
}

// isProcessKey says the builtin key is the process's (in BuiltinObjects: gad's
// namespace), not one a host Set.
func isProcessKey(key BuiltinType) bool {
	_, ok := (*processTable)[key]
	return ok
}

// inHostDict says o is an object a host shared with the VMs of its table —
// in a dict, an array, a module of it, at any depth, when it was built
// (hostShared: a snapshot, never what a dict holds now) —: never given a
// method nor changed by a VM.
func (b *StaticBuiltins) inHostDict(o Object) bool {
	if !identityObject(o) {
		return false
	}
	_, ok := b.hostShared[o]
	return ok
}

// identityObject says o is told by its identity (a pointer): one a map may
// key, one a method may be added to.
func identityObject(o Object) bool {
	if o == nil {
		return false
	}
	return reflect.ValueOf(o).Kind() == reflect.Pointer
}

// hostSharedOf are the objects with methods (or that take them) a host's
// builtins hold — its dicts, arrays, key-value arrays, sync dicts, modules,
// walked at any depth by a worklist (each container once: no depth cut, no
// recursion) —, by their identity.
func hostSharedOf(objs BuiltinObjectsMap) map[Object]struct{} {
	out := map[Object]struct{}{}
	// the containers walked: by their pointer and length (two arrays may
	// share a backing array) and kind
	type mark struct {
		p    uintptr
		n    int
		kind int
	}
	seen := map[mark]bool{}
	first := func(m mark) bool {
		if seen[m] {
			return false
		}
		seen[m] = true
		return true
	}
	var work []Object
	for k, o := range objs {
		if isProcessKey(k) {
			continue
		}
		switch o.(type) {
		case Dict, Array, *SyncDict, KeyValueArray, *KeyValue, StdModuleData, *StdModuleData:
			// what a host shares on purpose: its contents, never a VM's
			work = append(work, o)
		}
	}
	for len(work) > 0 {
		o := work[len(work)-1]
		work = work[:len(work)-1]
		if o == nil {
			continue
		}
		switch v := o.(type) {
		case Dict:
			if first(mark{reflect.ValueOf(v).Pointer(), len(v), 1}) {
				for _, m := range v {
					work = append(work, m)
				}
			}
			continue
		case Array:
			if len(v) == 0 || first(mark{reflect.ValueOf(v).Pointer(), len(v), 2}) {
				work = append(work, v...)
			}
			continue
		case KeyValueArray:
			if len(v) == 0 || first(mark{reflect.ValueOf(v).Pointer(), len(v), 3}) {
				for _, kv := range v {
					if kv != nil {
						work = append(work, kv)
					}
				}
			}
			continue
		case *KeyValue:
			if first(mark{reflect.ValueOf(v).Pointer(), 0, 4}) {
				work = append(work, v.K, v.V)
			}
			continue
		case *SyncDict:
			if first(mark{reflect.ValueOf(v).Pointer(), 0, 5}) {
				// its values read under its lock, walked after
				v.mu.RLock()
				for _, m := range v.Value {
					work = append(work, m)
				}
				v.mu.RUnlock()
			}
			continue
		case StdModuleData:
			work = append(work, v.Vars, v.Consts, v.Funcs)
			continue
		case *StdModuleData:
			if first(mark{reflect.ValueOf(v).Pointer(), 0, 6}) {
				work = append(work, v.Vars, v.Consts, v.Funcs)
			}
			continue
		}
		if !identityObject(o) {
			continue
		}
		switch o.(type) {
		case MethodAdder, IndexMethodAdder, *Type, MethodCaller:
			out[o] = struct{}{}
		}
	}
	return out
}

// inheritShared adds to b's snapshot of what a host shares the one of src,
// the table it was derived of (private, With): never lost by deriving.
func (b *StaticBuiltins) inheritShared(src *StaticBuiltins) {
	if b.hostShared == nil {
		b.hostShared = map[Object]struct{}{}
	}
	for o := range src.hostShared {
		b.hostShared[o] = struct{}{}
	}
}
