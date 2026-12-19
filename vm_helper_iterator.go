package gad

import (
	"fmt"
	"math"
)

// callDispatchedMethod invokes a method obtained from CallerMethodOfArgsTypes
// with SkipValidation so its parameter types are not re-validated: the dispatch
// already matched them by the argument types. This also avoids re-resolving a
// method's type symbols (e.g. `met iterator(r Range)`) against the current frame,
// which would be wrong when iteration is driven from a different frame.
func callDispatchedMethod(vm *VM, method CallerObject, args Array, na *NamedArgs) (Object, error) {
	c := Call{VM: vm, Args: Args{args}, SkipValidation: true}
	if na != nil {
		c.NamedArgs = *na
	}
	return DoCall(method, c)
}

func ToIterator(vm *VM, obj Object, na *NamedArgs) (l int, it Iterator, err error) {
	l = -1
	switch t := obj.(type) {
	case ObjectIterator:
		it = t
		switch t2 := t.GetIterator().(type) {
		case LengthIterator:
			l = t2.Length()
		}
		return
	case LengthIterator:
		it = t
		l = t.Length()
	case Iterator:
		it = t
	case CanIterabler:
		if t.CanIterate() {
			it = t.Iterate(vm, na)
			if itl, _ := it.(LengthIterator); itl != nil {
				l = itl.Length()
			}
		}
	case Iterabler:
		it = t.Iterate(vm, na)
		if itl, _ := it.(LengthIterator); itl != nil {
			l = itl.Length()
		}
	default:
		mc := vm.Builtins.Get(BuiltinIterator).(MethodCaller)
		if startMethod := mc.CallerMethodOfArgsTypes(ObjectTypeArray{obj.Type()}); startMethod != nil {
			if nextMethod := mc.CallerMethodOfArgsTypes(ObjectTypeArray{obj.Type(), TAny}); nextMethod != nil {
				if lenMethod := vm.Builtins.Get(BuiltinLen).(MethodCaller).CallerMethodOfArgsTypes(ObjectTypeArray{obj.Type()}); lenMethod != nil {
					var lenValue Object
					if lenValue, err = callDispatchedMethod(vm, lenMethod, Array{obj}, Dict{"check": Yes}.ToNamedArgs()); err == nil {
						switch t := lenValue.(type) {
						case Int:
							if t > math.MaxInt32 {
								err = ErrType.NewError(fmt.Sprintf("length(_ %s) = %d is grether then "+
									"math.MaxInt32 value", obj.Type(), int64(t)))
								return
							}
							l = int(t)
						default:
							err = ErrType.NewError(
								fmt.Sprintf("length(%s) result type expected %s, found %s", obj.Type().Name(),
									TInt.Name(), lenValue.Type().Name()))
							return
						}
					} else if IsError(err, ErrNotLengther) == nil {
						err = nil
					} else {
						return
					}
				}

				var (
					typeName string
					s        Str
				)

				if s, err = ToRepr(vm, startMethod); err != nil {
					return
				}
				typeName = "{start: " + string(s) + ", next: "

				if s, err = ToRepr(vm, nextMethod); err != nil {
					return
				}
				typeName += string(s) + "}"

				nextArgs := Array{obj, nil}

				it = NewIterator(
					func(vm *VM) (state *IteratorState, err error) {
						state = &IteratorState{}
						var val Object
						if val, err = callDispatchedMethod(vm, startMethod, Array{obj}, nil); err == nil {
							if arr, ok := val.(Array); ok && len(arr) == 2 {
								state.Value = arr[0]
								if e, _ := arr[1].(*KeyValue); e != nil {
									state.Entry = *e
								} else {
									state.Entry.K = Nil
									state.Entry.V = arr[1]
								}
							} else {
								state.Mode = IteratorStateModeDone
							}
						}
						return
					},
					func(vm *VM, state *IteratorState) (err error) {
						nextArgs[1] = state.Value
						var val Object
						if val, err = callDispatchedMethod(vm, nextMethod, nextArgs, nil); err == nil {
							if val == Nil {
								state.Mode = IteratorStateModeDone
							} else if arr, ok := val.(Array); ok && len(arr) == 2 {
								state.Value = arr[0]
								if e, _ := arr[1].(*KeyValue); e != nil {
									state.Entry = *e
								} else {
									state.Entry.K = Nil
									state.Entry.V = arr[1]
								}
							}
						}
						return
					}).
					SetInput(obj).
					SetItType(NewType(typeName, TIterator))
			}
		}
	}
	if err == nil && it == nil {
		err = ErrNotIterable.NewError(obj.Type().Name())
	}
	return
}

func ToStateIterator(vm *VM, obj Object, na *NamedArgs) (l int, sit *StateIteratorObject, err error) {
	var it Iterator
	if l, it, err = ToIterator(vm, obj, na); err == nil {
		sit = NewStateIteratorObject(vm, it)
	}
	return
}

func Iterate(vm *VM, it Iterator, init func(state *IteratorState) error, cb func(e *KeyValue) error) (err error) {
	var state *IteratorState
	state, err = it.Start(vm)
	if err == nil && init != nil {
		if err = init(state); err != nil {
			return
		}
	}
	for err == nil && state.Mode != IteratorStateModeDone {
		// the quota of allocation: a step made in Go is charged as an entry
		// (the builtin may keep it: collect, toArray, map…)
		if vm != nil && vm.allocOn && !vm.Charge(2*slotSize) {
			return ErrAllocLimit
		}
		if state.Mode != IteratorStateModeContinue {
			if err = cb(&state.Entry); err != nil {
				return
			}
		}
		state.Mode = IteratorStateModeEntry
		err = it.Next(vm, state)
	}
	return
}

func IterateObject(vm *VM, o Object, na *NamedArgs, init func(state *IteratorState) error, cb func(e *KeyValue) error) (err error) {
	var it Iterator
	if _, it, err = ToIterator(vm, o, na); err != nil {
		return
	} else if it != nil {
		return Iterate(vm, it, init, cb)
	} else {
		err = ErrNotIterable.NewError(o.Type().Name())
	}
	return
}

func CollectCb(vm *VM, o Object, na *NamedArgs, cb func(e *KeyValue, i *Int) Object) (values Array, err error) {
	var (
		l  int
		it Iterator
	)
	if l, it, err = ToIterator(vm, o, na); err == nil {
		var (
			state *IteratorState
			i     Int
		)

		if l > 0 {
			// the quota of allocation: the array, before it is made
			if vm != nil && !vm.chargeTimes(slotSize, int64(l)) {
				return nil, ErrAllocLimit
			}
			values = make(Array, l)
			state, err = it.Start(vm)
			for err == nil && state.Mode != IteratorStateModeDone {
				if state.Mode != IteratorStateModeContinue {
					values[i] = cb(&state.Entry, &i)
				}
				i++
				err = it.Next(vm, state)
			}
		} else {
			state, err = it.Start(vm)
			for err == nil && state.Mode != IteratorStateModeDone {
				if vm != nil && vm.allocOn && !vm.Charge(slotSize) {
					return nil, ErrAllocLimit
				}
				if state.Mode != IteratorStateModeContinue {
					values = append(values, cb(&state.Entry, &i))
				}
				i++
				err = it.Next(vm, state)
			}
		}
	}
	return
}

func ValuesOf(vm *VM, o Object, na *NamedArgs) (values Array, err error) {
	var ok bool

	if values, ok = o.(Array); ok {
		return values, nil
	}

	if g, _ := o.(ValuesGetter); g != nil {
		return g.Values(), nil
	}

	return CollectCb(vm, o, na, func(e *KeyValue, i *Int) Object {
		return e.V
	})
}

func ItemsOfCb(vm *VM, na *NamedArgs, cb func(kv *KeyValue) error, o ...Object) (err error) {
	if na == nil {
		na = NewNamedArgs()
	}
	for _, o := range o {
		if o == Nil {
			continue
		}

		switch t := o.(type) {
		case *KeyValue:
			err = cb(t)
		case ItemsGetter:
			err = t.Items(vm, func(i int, item *KeyValue) (err error) {
				return cb(item)
			})
		default:
			err = IterateObject(vm, o, na, nil, cb)
		}

		if err != nil {
			return
		}
	}
	return
}
