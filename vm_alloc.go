package gad

import (
	"math"
	"reflect"
)

// The quota of allocation of a run (RunOpts.MaxAlloc, VM.Charge): an
// estimate of the bytes made, where the collections and the texts grow.

// slotSize is the bytes charged for a slot of an Object (an element of an
// array, a value of a dict: its interface).
const slotSize = 16

// allocKind is the kind of a value that grows: 0, none.
func allocKind(o Object) int {
	switch o.(type) {
	case Str, RawStr:
		return 1
	case Bytes:
		return 2
	case Array:
		return 3
	case Dict:
		return 4
	case KeyValueArray:
		return 5
	}
	return 0
}

// allocSize is the shallow size of o as charged: the length of a text, the
// slots of a collection; 0, the rest.
func allocSize(o Object) int64 {
	switch v := o.(type) {
	case Str:
		return int64(len(v))
	case RawStr:
		return int64(len(v))
	case Bytes:
		return int64(len(v))
	case Array:
		return int64(len(v)) * slotSize
	case Dict:
		return int64(len(v)) * 2 * slotSize
	case KeyValueArray:
		return int64(len(v)) * 2 * slotSize
	}
	return 0
}

// chargeGrowth charges what an operation made — its result ("a" + "b",
// a + b, arr += v, d += {…}) of left, whose size was before (allocSize, read
// before the operation: a collection changed in place is left itself): a
// text all of it — a new one is made, its bytes copied —; a collection
// changed in place (the same storage as left) what it grew; a new one all
// of it.
func (vm *VM) chargeGrowth(before int64, left, result Object) {
	n := allocSize(result)
	if n == 0 {
		return
	}
	if sameStorage(left, result) {
		n -= before
	}
	if n > 0 {
		vm.Charge(n)
	}
}

// sameStorage says result is left changed in place: an array appended to
// in its capacity (the same first element), the same dict or key-value array.
func sameStorage(left, result Object) bool {
	switch r := result.(type) {
	case Array:
		l, ok := left.(Array)
		return ok && len(l) > 0 && len(r) > 0 && &l[0] == &r[0]
	case Dict:
		l, ok := left.(Dict)
		return ok && l != nil && r != nil && reflect.ValueOf(l).UnsafePointer() == reflect.ValueOf(r).UnsafePointer()
	case KeyValueArray:
		l, ok := left.(KeyValueArray)
		return ok && len(l) > 0 && len(r) > 0 && &l[0] == &r[0]
	}
	return false
}

// chargeTimes charges size times count (saturated: no overflow); false,
// the quota spent (or none when there is no quota: true).
func (vm *VM) chargeTimes(size, count int64) bool {
	if !vm.allocOn || size <= 0 || count <= 0 {
		return true
	}
	if size > math.MaxInt64/count {
		// more than can be counted: never within a quota
		return vm.Charge(math.MaxInt64)
	}
	return vm.Charge(size * count)
}

// chargedRepeat is f (repeat(x, n), strings.repeat(s, n)) charging the
// quota of allocation before it allocates: the size of x times n.
func chargedRepeat(f CallableFunc) CallableFunc {
	return func(c Call) (Object, error) {
		if c.VM != nil && c.VM.allocOn && c.Args.Length() == 2 {
			if n, ok := ToGoInt(c.Args.Get(1)); ok {
				size := allocSize(c.Args.Get(0))
				if allocKind(c.Args.Get(0)) == 0 {
					size = int64(len(c.Args.Get(0).ToString()))
				}
				if !c.VM.chargeTimes(size, int64(n)) {
					return Nil, ErrAllocLimit
				}
			}
		}
		return f(c)
	}
}
