package gad

import (
	"strconv"
	"strings"
)

// NewValueClass is the type of a NewValue.
var NewValueClass = NewClass("NewValue", nil)

// NewValue is a `new(…)` in the arguments of another (`new(; m=new(; top=1))`):
// its arguments, made a value of the type of the field or the item it is
// given to when it is given (AcceptTypedValue) — that type is known then, not
// where it is written.
type NewValue struct {
	ObjectImpl
	Args      Array
	NamedArgs KeyValueArray
}

func (o *NewValue) Type() ObjectType { return NewValueClass }

func (o *NewValue) ToString() string {
	var b strings.Builder
	b.WriteString("new(")
	for i, a := range o.Args {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(a.ToString())
	}
	if len(o.NamedArgs) > 0 {
		b.WriteString("; ")
		for i, kv := range o.NamedArgs {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(kv.K.ToString() + "=" + kv.V.ToString())
		}
	}
	b.WriteString(")")
	return b.String()
}

func (o *NewValue) IsFalsy() bool { return false }

func (o *NewValue) Equal(right Object) bool { return Object(o) == right }

// Make is the value of type t its arguments make: t called with them.
func (o *NewValue) Make(vm *VM, t Object) (Object, error) {
	return DoCall(t.(CallerObject), Call{VM: vm, Args: Args{o.Args}, NamedArgs: *NewNamedArgs(o.NamedArgs)})
}

// NewValueFunc is the builtin `:newValue(…)`: a NewValue of its arguments.
func NewValueFunc(c Call) (Object, error) {
	return &NewValue{Args: c.Args.Values(), NamedArgs: c.NamedArgs.Join()}, nil
}

// TypedValueFunc is the builtin `:typedValue(v, nullable, name, T…)`, what is
// given to the var or the const name declared with a type: v made a value of
// one of the types (AcceptTypedValue).
func TypedValueFunc(c Call) (Object, error) {
	if err := c.Args.CheckMinLen(4); err != nil {
		return nil, err
	}
	nullable := !c.Args.Get(1).IsFalsy()
	name := c.Args.Get(2).ToString()
	var types FieldTypes
	for i := 3; i < c.Args.Length(); i++ {
		t, ok := c.Args.Get(i).(TypeAssigner)
		if !ok {
			return nil, ErrType.NewErrorf("%s is not a type", ReprQuote(c.Args.Get(i).Type().Name()))
		}
		types = append(types, t)
	}
	return AcceptTypedValue(c.VM, strconv.Quote(name), types, nullable, c.Args.Get(0))
}
