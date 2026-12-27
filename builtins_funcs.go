package gad

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gad-lang/gad/token"
)

func BuiltinMakeArrayFunc(n int, arg Object) (Object, error) {
	if n <= 0 {
		return arg, nil
	}

	arr, ok := arg.(Array)
	if !ok {
		ret := make(Array, n)
		for i := 1; i < n; i++ {
			ret[i] = Nil
		}
		ret[0] = arg
		return ret, nil
	}

	length := len(arr)
	if n <= length {
		return arr[:n], nil
	}

	ret := make(Array, n)
	x := copy(ret, arr)
	for i := x; i < n; i++ {
		ret[i] = Nil
	}
	return ret, nil
}

// BuiltinMakeArrayRestFunc backs the private :makeArrayRest builtin used by
// array destructuring with a trailing `*rest` target. n is the number of fixed
// targets before the rest. It returns an Array of n+1 elements: indices 0..n-1
// are arg's elements (padded with Nil when arg is shorter) and index n is the
// remaining elements (arg[n:]) as a fresh Array, empty when arg has n or fewer
// elements.
func BuiltinMakeArrayRestFunc(n int, arg Object) (Object, error) {
	if n < 0 {
		n = 0
	}

	arr, ok := arg.(Array)
	if !ok {
		if arg == Nil {
			arr = nil
		} else {
			arr = Array{arg}
		}
	}

	length := len(arr)
	ret := make(Array, n+1)
	for i := 0; i < n; i++ {
		if i < length {
			ret[i] = arr[i]
		} else {
			ret[i] = Nil
		}
	}
	if length > n {
		rest := make(Array, length-n)
		copy(rest, arr[n:])
		ret[n] = rest
	} else {
		ret[n] = Array{}
	}
	return ret, nil
}

func BuiltinAppendFunc(c Call) (Object, error) {
	target, ok := c.Args.ShiftOk()
	if !ok {
		return Nil, ErrWrongNumArguments.NewError("want>=1 got=0")
	}

	switch obj := target.(type) {
	case Array:
		for _, arg := range c.Args {
			obj = arg.AppendToArray(obj)
		}
		return obj, nil
	case Bytes:
		n := 0
		for _, args := range c.Args {
			for _, v := range args {
				n++
				switch vv := v.(type) {
				case Int:
					obj = append(obj, byte(vv))
				case Uint:
					obj = append(obj, byte(vv))
				case Char:
					obj = append(obj, byte(vv))
				default:
					return Nil, NewArgumentTypeError(
						strconv.Itoa(n),
						"int|uint|char",
						vv.Type().Name(),
					)
				}
			}
		}
		return obj, nil
	case *MethodInterface:
		// append(mi, mi2, …) merges method interfaces into a new one
		items := []*MethodInterface{obj}
		n := 0
		for _, args := range c.Args {
			for _, v := range args {
				n++
				mi, ok := v.(*MethodInterface)
				if !ok {
					return Nil, NewArgumentTypeError(
						strconv.Itoa(n), "MethodInterface", v.Type().Name())
				}
				items = append(items, mi)
			}
		}
		return mergeMethodInterfaces(items...), nil
	case *NilType:
		ret := make(Array, 0, c.Args.Length())
		for _, arg := range c.Args {
			ret = arg.AppendToArray(ret)
		}
		return ret, nil
	case Appender:
		return obj.AppendObjects(c.VM, c.Args.Values()...)
	default:
		return Nil, NewArgumentTypeError(
			"1st",
			"array",
			obj.Type().Name(),
		)
	}
}

func BuiltinDeleteFunc(c Call) (_ Object, err error) {
	var (
		target = &Arg{
			Name: "target",
			TypeAssertion: NewTypeAssertion(TypeAssertionHandlers{
				"indexDeleter": IsIndexDeleter,
			}),
		}
		key = &Arg{}
	)
	if err = c.Args.Destructure(target, key); err != nil {
		return
	}
	return Nil, target.Value.(IndexDeleter).IndexDelete(c.VM, key.Value)
}

func BuiltinCopyFunc(c Call) (_ Object, err error) {
	switch c.Args.Length() {
	case 2:
		var (
			w = &Arg{
				Name: "writer",
				TypeAssertion: &TypeAssertion{
					Handlers: map[string]TypeAssertionHandler{
						"writer": func(v Object) (ok bool) {
							return WriterFrom(v) != nil
						},
					},
				},
			}
			r = &Arg{
				Name: "reader",
				TypeAssertion: &TypeAssertion{
					Handlers: map[string]TypeAssertionHandler{
						"reader": func(v Object) (ok bool) {
							return ReaderFrom(v) != nil
						},
					},
				},
			}
		)

		if err = c.Args.Destructure(w, r); err != nil {
			return
		}

		var n int64
		n, err = io.Copy(WriterFrom(w.Value).GoWriter(), ReaderFrom(r.Value).GoReader())
		return Int(n), err
	default:
		if err = c.Args.CheckLen(1); err != nil {
			return
		}
	}

	switch t := c.Args.GetOnly(0).(type) {
	case Copier:
		return t.Copy(), nil
	default:
		return t, nil
	}
}

func BuiltinDeepCopyFunc(c Call) (_ Object, err error) {
	if err = c.Args.CheckLen(1); err != nil {
		return
	}

	switch t := c.Args.GetOnly(0).(type) {
	case DeepCopier:
		return t.DeepCopy(c.VM)
	case Copier:
		return t.Copy(), nil
	default:
		return t, nil
	}
}

func BuiltinRepeatFunc(arg Object, count int) (ret Object, err error) {
	if count < 0 {
		return nil, NewArgumentTypeError(
			"2nd",
			"non-negative integer",
			"negative integer",
		)
	}

	switch v := arg.(type) {
	case Array:
		out := make(Array, 0, len(v)*count)
		for i := 0; i < count; i++ {
			out = append(out, v...)
		}
		ret = out
	case Str:
		ret = Str(strings.Repeat(string(v), count))
	case Bytes:
		ret = Bytes(bytes.Repeat(v, count))
	default:
		err = NewArgumentTypeError(
			"1st",
			"array|string|bytes",
			arg.Type().Name(),
		)
	}
	return
}

func BuiltinContainsFunc(arg0, arg1 Object) (Object, error) {
	var ok bool
	switch obj := arg0.(type) {
	case Dict:
		_, ok = obj[arg1.ToString()]
	case *SyncDict:
		_, ok = obj.Get(arg1.ToString())
	case Array:
		for _, item := range obj {
			if item.Equal(arg1) {
				ok = true
				break
			}
		}
	case *NamedArgs:
		ok = obj.Contains(arg1.ToString())
	case Str:
		ok = strings.Contains(string(obj), arg1.ToString())
	case Bytes:
		switch v := arg1.(type) {
		case Int:
			ok = bytes.Contains(obj, []byte{byte(v)})
		case Uint:
			ok = bytes.Contains(obj, []byte{byte(v)})
		case Char:
			ok = bytes.Contains(obj, []byte{byte(v)})
		case Str:
			ok = bytes.Contains(obj, []byte(v))
		case Bytes:
			ok = bytes.Contains(obj, v)
		default:
			return Nil, NewArgumentTypeError(
				"2nd",
				"int|uint|string|char|bytes",
				arg1.Type().Name(),
			)
		}
	case *NilType:
	default:
		return Nil, NewArgumentTypeError(
			"1st",
			"dict|array|string|bytes|namedArgs",
			arg0.Type().Name(),
		)
	}
	return Bool(ok), nil
}

func BuiltinLenFunc(c Call) (_ Object, err error) {
	if err = c.Args.CheckLen(1); err != nil {
		return
	}
	if v, ok := c.Args.Shift().(LengthGetter); ok {
		return Int(v.Length()), nil
	} else if !c.NamedArgs.GetValue("check").IsFalsy() {
		return nil, ErrNotLengther
	}
	return Int(0), nil
}

func BuiltinCapFunc(arg Object) Object {
	var n int
	switch v := arg.(type) {
	case Array:
		n = cap(v)
	case Bytes:
		n = cap(v)
	}
	return Int(n)
}

func BuiltinSortFunc(vm *VM, arg Object, less CallerObject) (ret Object, err error) {
	switch obj := arg.(type) {
	case Sorter:
		ret, err = obj.Sort(vm, less)
	case Str:
		s := []rune(obj)
		sort.Slice(s, func(i, j int) bool {
			return s[i] < s[j]
		})
		ret = Str(s)
	case Bytes:
		sort.Slice(obj, func(i, j int) bool {
			return obj[i] < obj[j]
		})
		ret = arg
	case *NilType:
		ret = Nil
	default:
		ret = Nil
		err = NewArgumentTypeError(
			"1st",
			"array|string|bytes",
			arg.Type().Name(),
		)
	}
	return
}

func BuiltinSortReverseFunc(vm *VM, arg Object, less CallerObject) (Object, error) {
	switch obj := arg.(type) {
	case ReverseSorter:
		return obj.SortReverse(vm)
	case Str:
		s := []rune(obj)
		sort.Slice(s, func(i, j int) bool {
			return s[j] < s[i]
		})
		return Str(s), nil
	case Bytes:
		sort.Slice(obj, func(i, j int) bool {
			return obj[j] < obj[i]
		})
		return obj, nil
	case *NilType:
		return Nil, nil
	}

	return Nil, NewArgumentTypeError(
		"1st",
		"array|string|bytes",
		arg.Type().Name(),
	)
}

// callbackArgs are the arguments a callback of map/filter/each/reduce takes
// of args (issue #21): a function of fixed params is called with as many as it
// declares — `filter(xs, (v) => v > 1)` —; any other with all. The slice shares
// args' array, so what the iteration writes into args is what it gets.
func callbackArgs(cb Object, args Array) Array {
	if f, ok := cb.(*CompiledFunction); ok && !f.Params.Variadic() && f.Params.Len() < len(args) {
		return args[:f.Params.Len()]
	}
	return args
}

func BuiltinFilterFunc(c Call) (_ Object, err error) {
	var (
		iterabler = &Arg{
			Name: "iterable",
			TypeAssertion: NewTypeAssertion(TypeAssertionHandlers{
				"iterable": func(v Object) bool {
					return Iterable(c.VM, v)
				},
				"filterable": Filterable,
			}),
		}

		callback = &Arg{
			Name: "callback",
			TypeAssertion: NewTypeAssertion(TypeAssertionHandlers{
				"callable": Callable,
			}),
		}
	)

	if err = c.Args.Destructure(iterabler, callback); err != nil {
		return
	}

	var (
		args   = Array{Nil, Nil, iterabler.Value}
		caller VMCaller
	)

	if caller, err = NewInvoker(c.VM, callback.Value).Caller(Args{callbackArgs(callback.Value, args)}, &c.NamedArgs); err != nil {
		return
	}

	if Filterable(iterabler.Value) {
		return iterabler.Value.(Filterabler).Filter(c.VM, args, caller)
	}

	var it Iterator
	if _, it, err = ToIterator(c.VM, iterabler.Value, &c.NamedArgs); err != nil {
		return
	}
	return IteratorObject(NewPipedInvokeIterator(it, args, 0, caller).
		SetType(TFilterIterator).
		SetPostCall(func(state *IteratorState, ret Object) error {
			if ret.IsFalsy() {
				state.Mode = IteratorStateModeContinue
			}
			return nil
		})), nil
}

func BuiltinMapFunc(c Call) (_ Object, err error) {
	var (
		iterabler = &Arg{
			Name: "iterable",
			TypeAssertion: NewTypeAssertion(TypeAssertionHandlers{
				"mapable": Mapable,
				"iterable": func(v Object) bool {
					return Iterable(c.VM, v)
				},
			}),
		}

		callback = &Arg{
			Name: "callback",
			TypeAssertion: NewTypeAssertion(TypeAssertionHandlers{
				"callable": Callable,
			}),
		}

		update = &NamedArgVar{
			Name:  "update",
			Value: False,
		}

		nokey = &NamedArgVar{
			Name:  "nokey",
			Value: False,
		}

		canUpdate bool
	)

	if err = c.NamedArgs.Get(update, nokey); err != nil {
		return
	}

	if canUpdate = !update.Value.IsFalsy(); canUpdate {
		iterabler.AcceptHandler("IndexSetter", func(v Object) bool {
			_, ok := v.(IndexSetter)
			return ok
		})
	}

	if err = c.Args.Destructure(iterabler, callback); err != nil {
		return
	}

	var (
		args   = Array{Nil}
		caller VMCaller
	)

	if nokey.Value.IsFalsy() {
		args = append(args, Nil)
	}

	if caller, err = NewInvoker(c.VM, callback.Value).Caller(Args{callbackArgs(callback.Value, args)}, &c.NamedArgs); err != nil {
		return
	}

	if Mapable(iterabler.Value) {
		return iterabler.Value.(Mapabler).Map(c, bool(update.Value.(Bool)), args, caller)
	}

	var it Iterator
	if _, it, err = ToIterator(c.VM, iterabler.Value, &c.NamedArgs); err != nil {
		return
	}

	fe := NewPipedInvokeIterator(it, args, 0, caller).
		SetType(TMapIterator)

	if canUpdate {
		var indexSetter IndexSetter
		switch t := iterabler.Value.(type) {
		case Array:
			indexSetter = &t
		case IndexSetter:
			indexSetter = t
		}
		fe.SetPostCall(func(state *IteratorState, ret Object) (err error) {
			err = indexSetter.IndexSet(c.VM, state.Entry.K, ret)
			state.Entry.V = ret
			return
		})
		iterabler.Value = indexSetter
	}

	return IteratorObject(fe), nil
}

func BuiltinEnumerateFunc(c Call) (_ Object, err error) {
	if err := c.Args.CheckLen(1); err != nil {
		return nil, err
	}
	var (
		v  = c.Args.Get(0)
		it Iterator
		i  Int
	)
	if _, it, err = ToIterator(c.VM, v, &c.NamedArgs); err != nil {
		return
	}
	if values := c.NamedArgs.MustGetValue("values"); !values.IsFalsy() {
		return TypedIteratorObject(TEnumerateIterator, WrapIterator(it, func(state *IteratorState) error {
			state.Entry.K = i
			i++
			return nil
		})), nil
	} else if keys := c.NamedArgs.MustGetValue("keys"); !keys.IsFalsy() {
		return TypedIteratorObject(TEnumerateIterator, WrapIterator(it, func(state *IteratorState) error {
			state.Entry.V = state.Entry.K
			state.Entry.K = i
			i++
			return nil
		})), nil
	}
	return TypedIteratorObject(TEnumerateIterator, WrapIterator(it, func(state *IteratorState) error {
		kv := state.Entry
		state.Entry.K = i
		state.Entry.V = &kv
		i++
		return nil
	})), nil
}

func BuiltinEachFunc(c Call) (_ Object, err error) {
	var (
		iterabler = &Arg{
			Name: "iterable",
			TypeAssertion: NewTypeAssertion(TypeAssertionHandlers{
				"iterable": func(v Object) bool {
					return Iterable(c.VM, v)
				},
			}),
		}

		callback = &Arg{
			Name: "callback",
			TypeAssertion: NewTypeAssertion(TypeAssertionHandlers{
				"callable": Callable,
			}),
		}
	)

	if c.Args.Length() == 1 {
		if err = c.Args.Destructure(iterabler); err != nil {
			return
		}

		err = IterateObject(c.VM, iterabler.Value, &c.NamedArgs, nil, func(e *KeyValue) (err error) {
			return
		})
		return iterabler.Value, err
	} else if err = c.Args.Destructure(iterabler, callback); err != nil {
		return
	}

	var (
		args   = Array{Nil, Nil}
		caller VMCaller
	)

	if caller, err = NewInvoker(c.VM, callback.Value).Caller(Args{callbackArgs(callback.Value, args)}, &c.NamedArgs); err != nil {
		return
	}

	err = IterateObject(c.VM, iterabler.Value, &c.NamedArgs, nil, func(e *KeyValue) (err error) {
		args[0] = e.K
		args[1] = e.V
		_, err = caller.Call()
		return
	})

	return iterabler.Value, err
}

func BuiltinReduceFunc(c Call) (_ Object, err error) {
	var (
		iterabler = &Arg{
			Name: "iterable",
			TypeAssertion: NewTypeAssertion(TypeAssertionHandlers{
				"reducable": Reducable,
				"iterable": func(v Object) bool {
					return Iterable(c.VM, v)
				},
			}),
		}

		callback = &Arg{
			Name: "callback",
			TypeAssertion: NewTypeAssertion(TypeAssertionHandlers{
				"callable": Callable,
			}),
		}

		args   = Array{Nil, Nil, Nil}
		caller VMCaller
	)

	if c.Args.Length() == 3 {
		initialArg := &Arg{}
		if err = c.Args.Destructure(iterabler, callback, initialArg); err != nil {
			return
		}
		args[0] = initialArg.Value
	} else {
		if err = c.Args.Destructure(iterabler, callback); err != nil {
			return
		}
	}

	if caller, err = NewInvoker(c.VM, callback.Value).Caller(Args{callbackArgs(callback.Value, args)}, &c.NamedArgs); err != nil {
		return
	}

	if Reducable(iterabler.Value) {
		return iterabler.Value.(Reducer).Reduce(c.VM, args[0], args, caller)
	}

	var it Iterator
	if _, it, err = ToIterator(c.VM, iterabler.Value, &c.NamedArgs); err != nil {
		return
	}

	// with no initial value the first element is it: the callback is called
	// from the second on
	first := args[0] == Nil
	err = Iterate(c.VM, it, nil, func(e *KeyValue) error {
		if first {
			first = false
			args[0] = e.V
			return nil
		}
		args[1], args[2] = e.V, e.K
		ret, err := Val(caller.Call())
		if err != nil {
			return err
		}
		args[0] = ret
		return nil
	})
	return args[0], err
}

func BuiltinTypeNameFunc(arg Object) Object { return Str(arg.Type().Name()) }

func BuiltinCharsFunc(arg Object) (ret Object, err error) {
	switch obj := arg.(type) {
	case Str:
		s := string(obj)
		ret = make(Array, 0, utf8.RuneCountInString(s))
		sz := len(obj)
		i := 0

		for i < sz {
			r, w := utf8.DecodeRuneInString(s[i:])
			if r == utf8.RuneError {
				return Nil, nil
			}
			ret = append(ret.(Array), Char(r))
			i += w
		}
	case Bytes:
		ret = make(Array, 0, utf8.RuneCount(obj))
		sz := len(obj)
		i := 0

		for i < sz {
			r, w := utf8.DecodeRune(obj[i:])
			if r == utf8.RuneError {
				return Nil, nil
			}
			ret = append(ret.(Array), Char(r))
			i += w
		}
	default:
		ret = Nil
		err = NewArgumentTypeError(
			"1st",
			"string|bytes",
			arg.Type().Name(),
		)
	}
	return
}

func BuiltinPrintfFunc(c Call) (_ Object, err error) {
	var (
		out = &NamedArgVar{
			Value:         c.VM.StdOut,
			TypeAssertion: TypeAssertionFromTypes(TWriter),
		}
		n int
	)

	if err = c.NamedArgs.Get(out); err != nil {
		return
	}

	w := out.Value.(Writer)

	switch size := c.Args.Length(); size {
	case 0:
		err = ErrWrongNumArguments.NewError("want>=1 got=0")
	case 1:
		n, err = fmt.Fprint(w, c.Args.Get(0).ToString())
	default:
		format, _ := c.Args.ShiftOk()
		vargs := make([]any, 0, size-1)
		for i := 0; i < size-1; i++ {
			vargs = append(vargs, FmtArg(c.VM, c.Args.Get(i)))
		}
		n, err = fmt.Fprintf(w, format.ToString(), vargs...)
	}
	return Int(n), err
}

func BuiltinCloseFunc(c Call) (ret Object, err error) {
	if err = c.Args.CheckMinLen(1); err != nil {
		return
	}
	if l := c.Args.Length(); l == 1 {
		ret = c.Args.GetOnly(0)
		if c := CloserFrom(ret); c != nil {
			err = c.Close()
		}
		return
	}

	c.Args.Walk(func(i int, arg Object) any {
		if c := CloserFrom(arg); c != nil {
			if err = c.Close(); err != nil {
				return err
			}
		}
		return nil
	})

	return
}

func BuiltinReadFunc(c Call) (ret Object, err error) {
	var (
		reader = &Arg{
			Name: "reader",
			TypeAssertion: &TypeAssertion{
				Handlers: map[string]TypeAssertionHandler{
					"reader": func(v Object) (ok bool) {
						return ReaderFrom(v) != nil
					},
				},
			},
		}

		limit = &NamedArgVar{
			Name:          "limit",
			Value:         Int(0),
			TypeAssertion: TypeAssertionFromTypes(TInt),
		}
		close = &NamedArgVar{
			Name:  "close",
			Value: No,
		}
		b        []byte
		buffered bool
	)

	switch c.Args.Length() {
	case 0:
		reader.Value = c.VM.StdIn
	case 2:
		buffered = true
		var buffer = &Arg{
			Name:          "buffer",
			TypeAssertion: TypeAssertionFromTypes(TBytes),
		}

		if err = c.Args.Destructure(reader, buffer); err != nil {
			return
		}

		b = buffer.Value.(Bytes)
	default:
		if err = c.Args.Destructure(reader); err != nil {
			return
		}
	}

	if err = c.NamedArgs.Get(limit, close); err != nil {
		return
	}

	var l, s int

	if buffered {
		l = len(b)
	} else {
		if l = int(limit.Value.(Int)); l < 0 {
			l = 0
		}
	}

	if l == 0 {
		if buffered {
			return Bytes{}, nil
		}
		b, err = io.ReadAll(ReaderFrom(reader.Value).GoReader())
		s = len(b)
	} else {
		if len(b) == 0 {
			b = make([]byte, l)
		}
		s, err = ReaderFrom(reader.Value).Read(b)
	}

	if !close.Value.IsFalsy() {
		_, err = c.VM.Builtins.Call(BuiltinClose, Call{VM: c.VM, Args: Args{Array{reader.Value}}})
	}

	if err != nil {
		return
	}

	return Bytes(b[:s]), nil
}

func BuiltinWriteFunc(c Call) (ret Object, err error) {
	var (
		w     io.Writer = c.VM.StdOut
		total Int
		n     int
		write = func(w io.Writer, obj Object) (i int64, err error) {
			_, i, err = c.VM.ObjectToWriter.WriteTo(c.VM, w, obj)
			return
		}
		convert CallerObject
	)

	if err = c.Args.CheckMinLen(1); err != nil {
		return
	}

	arg := c.Args.Get(0)
	if w2 := WriterFrom(arg); w2 != nil {
		w = w2
		c.Args.Shift()
	}

	if convertValue := c.NamedArgs.GetValueOrNil("convert"); convertValue != nil {
		convert = convertValue.(CallerObject)
	}

	if convert == nil {
		c.Args.Walk(func(i int, arg Object) any {
			switch t := arg.(type) {
			case RawStr:
				n, err = w.Write([]byte(t))
				total += Int(n)
			default:
				var n2 int64
				n2, err = write(w, arg)
				total += Int(n2)
			}
			return err
		})
	} else {
		var (
			convertCallArgs = Array{
				NewWriter(w),
				&Function{
					Value: func(c Call) (_ Object, err error) {
						var i int64
						i, err = write(c.Args.MustGet(0).(Writer), c.Args.MustGet(1))
						return Int(i), err
					},
				},
				nil,
			}
			caller VMCaller
		)
		if caller, err = NewInvoker(c.VM, convert).Caller(Args{convertCallArgs}, nil); err != nil {
			return
		}

		c.Args.Walk(func(i int, arg Object) any {
			switch t := arg.(type) {
			case RawStr:
				n, err = w.Write([]byte(t))
				total += Int(n)
			default:
				var iO Object
				convertCallArgs[2] = t
				iO, err = caller.Call()
				if i, ok := iO.(Int); ok {
					total += i
				}
			}
			return err
		})
	}

	if !c.NamedArgs.GetValue("close").IsFalsy() {
		_, err = c.VM.Builtins.Call(BuiltinClose, Call{VM: c.VM, Args: Args{Array{arg}}})
	}

	return total, err
}

func BuiltinMultiValueDictFunc(c Call) (ret Object, err error) {
	var (
		d  = Dict{}
		cb = func(kv *KeyValue) error {
			k := kv.K.ToString()
			if arr, ok := d[k].(Array); ok {
				d[k] = append(arr, kv.V)
			} else {
				d[k] = Array{kv.V}
			}
			return nil
		}
	)

	if c.Args.IsFalsy() {
		err = ItemsOfCb(c.VM, nil, cb, &c.NamedArgs)
	} else {
		err = c.Args.Items(c.VM, func(_ int, item *KeyValue) (err error) {
			return ItemsOfCb(c.VM, &c.NamedArgs, cb, item.V)
		})
	}
	ret = d
	return
}

func BuiltinPrintFunc(c Call) (bytesWritten Object, err error) {
	if err = c.Args.CheckMinLen(1); err != nil {
		return
	}

	var (
		state             = PrinterStateFromCall(&c)
		startBytesWritten = state.bytesWriten
	)

	defer func() {
		bytesWritten = Int(state.bytesWriten - startBytesWritten)
	}()

	err = state.PrintFromArgs([]byte{' '}, c.Args)
	return
}

func BuiltinPrintlnFunc(c Call) (bytesWritten Object, err error) {
	if c.Args.Length() == 0 {
		_, err = c.VM.Write([]byte{'\n'})
		return Int(1), err
	}

	var (
		state             = PrinterStateFromCall(&c)
		startBytesWritten = state.bytesWriten
	)

	defer func() {
		bytesWritten = Int(state.bytesWriten - startBytesWritten)
	}()

	if err = state.PrintFromArgs([]byte{' '}, c.Args); err != nil {
		return
	}

	_, err = state.Write([]byte{'\n'})
	return
}

func BuiltinSprintfFunc(c Call) (ret Object, err error) {
	ret = Nil
	switch size := c.Args.Length(); size {
	case 0:
		err = ErrWrongNumArguments.NewError("want>=1 got=0")
	case 1:
		ret = Str(c.Args.Get(0).ToString())
	default:
		format, _ := c.Args.ShiftOk()
		vargs := make([]any, 0, size-1)
		for i := 0; i < size-1; i++ {
			vargs = append(vargs, FmtArg(c.VM, c.Args.Get(i)))
		}
		ret = Str(fmt.Sprintf(format.ToString(), vargs...))
	}
	return
}

func BuiltinIsFunc(c Call) (ok Object, err error) {
	if err = c.Args.CheckMinLen(2); err != nil {
		return
	}
	ok = True
	var (
		types     []ObjectType
		t         = c.Args.Shift()
		argt      ObjectType
		assertion *TypeAssertion
	)

	if arr, ok_ := t.(Array); ok_ {
		types = make(ObjectTypeArray, len(arr))
		for i, t := range arr {
			switch t2 := t.(type) {
			case ObjectType:
				types[i] = t2
			default:
				return nil, NewArgumentTypeError(fmt.Sprintf("1st [%d]", i), "type", "object")
			}
		}
		assertion = TypeAssertionFromTypes(types...)
	} else {
		if t, ok := t.(ObjectType); !ok {
			return nil, NewArgumentTypeError("1st", "type|array of types", "object")
		} else {
			assertion = TypeAssertionFromTypes(t)
		}
	}

	// Walk stops at the first non-nil result, so keep walking (nil) until a
	// value does not match; returning the bool itself used to stop after the
	// first value, so `is(int, 1, "x")` reported true.
	c.Args.Walk(func(i int, arg Object) any {
		argt = c.VM.ResolveType(arg.Type())
		if expectedNames := assertion.AcceptType(argt); expectedNames != "" {
			ok = False
			return ok
		}
		return nil
	})

	return
}

func BuiltinNamedParamTypeCheckFunc(c Call) (val Object, err error) {
	var (
		nameArg = &Arg{
			Name:          "NamedParam",
			TypeAssertion: TypeAssertionFromTypes(TStr),
		}

		typesArg = &Arg{
			Name: "types",
		}

		valueArg = &Arg{
			Name: "value",
		}
	)
	if err = c.Args.Destructure(nameArg, typesArg, valueArg); err != nil {
		return
	}

	val = Nil
	var badTypes string
	if badTypes, err = NamedParamTypeCheck(string(nameArg.Value.(Str)), typesArg.Value, valueArg.Value); err != nil {
		return
	} else if badTypes != "" {
		err = NewArgumentTypeError(
			"2st (types)",
			badTypes,
			typesArg.Value.Type().Name(),
		)
	}
	return
}

func BuiltinIsErrorFunc(c Call) (ret Object, err error) {
	ret = False
	switch c.Args.Length() {
	case 1:
		// We have Error, BuiltinError and also user defined error types.
		if _, ok := c.Args.Get(0).(error); ok {
			ret = True
		}
	case 2:
		if err, ok := c.Args.Get(0).(error); ok {
			if target, ok := c.Args.Get(1).(error); ok {
				ret = Bool(errors.Is(err, target))
			}
		}
	default:
		err = ErrWrongNumArguments.NewError(
			"want=1..2 got=", strconv.Itoa(c.Args.Length()))
	}
	return
}

func BuiltinIsIntFunc(arg Object) Object {
	_, ok := arg.(Int)
	return Bool(ok)
}

func BuiltinIsUintFunc(arg Object) Object {
	_, ok := arg.(Uint)
	return Bool(ok)
}

func BuiltinIsFloatFunc(arg Object) Object {
	_, ok := arg.(Float)
	return Bool(ok)
}

func BuiltinIsCharFunc(arg Object) Object {
	_, ok := arg.(Char)
	return Bool(ok)
}

func BuiltinIsBoolFunc(arg Object) Object {
	_, ok := arg.(Bool)
	return Bool(ok)
}

func BuiltinIsStrFunc(arg Object) Object {
	_, ok := arg.(Str)
	return Bool(ok)
}

func BuiltinIsRawStrFunc(arg Object) Object {
	_, ok := arg.(RawStr)
	return Bool(ok)
}

func BuiltinIsBytesFunc(arg Object) Object {
	_, ok := arg.(Bytes)
	return Bool(ok)
}

func BuiltinIsDictFunc(arg Object) Object {
	_, ok := arg.(Dict)
	return Bool(ok)
}

func BuiltinIsSyncDictFunc(arg Object) Object {
	_, ok := arg.(*SyncDict)
	return Bool(ok)
}

func BuiltinIsArrayFunc(arg Object) Object {
	_, ok := arg.(Array)
	return Bool(ok)
}

func BuiltinIsNilFunc(arg Object) Object {
	_, ok := arg.(*NilType)
	return Bool(ok)
}

func BuiltinIsFunctionFunc(arg Object) Object {
	return Bool(IsFunction(arg))
}

func BuiltinIsCallableFunc(arg Object) Object {
	return Bool(Callable(arg))
}

func BuiltinIsIterableFunc(vm *VM, arg Object) Object {
	switch arg.(type) {
	case Iterator:
		return True
	case Iterabler:
		if cit, _ := arg.(CanIterabler); cit != nil {
			return Bool(cit.CanIterate())
		}
		return True
	}

	t := vm.Builtins.Get(BuiltinIterator)
	m := t.(MethodCaller).CallerMethodOfArgsTypes(ObjectTypeArray{arg.Type()})
	if tm, _ := m.(*TypedCallerMethod); tm != nil {
		return Bool(!tm.types[0].Equal(TAny))
	}
	return False
}
func BuiltinIsIteratorFunc(arg Object) Object {
	return Bool(IsIterator(arg))
}

func BuiltinIterateFunc(c Call) (_ Object, err error) {
	if err := c.Args.CheckLen(1); err != nil {
		return nil, err
	}

	var (
		v  = c.Args.Get(0)
		it Iterator
	)

	if _, it, err = ToIterator(c.VM, v, &c.NamedArgs); err != nil {
		return
	}

	return IteratorObject(it), nil
}

func BuiltinIterationDoneFunc(c Call) (_ Object, err error) {
	if err = c.Args.CheckLen(1); err != nil {
		return
	}
	if ite := ToIterationDoner(c.Args.GetOnly(1)); ite != nil {
		err = ite.IterationDone(c.VM)
	}
	return
}

func BuiltinKeysFunc(c Call) (_ Object, err error) {
	if err := c.Args.CheckLen(1); err != nil {
		return nil, err
	}
	var (
		v  = c.Args.Get(0)
		it Iterator
	)
	if _, it, err = ToIterator(c.VM, v, &c.NamedArgs); err != nil {
		return
	}
	return TypedIteratorObject(TKeysIterator, CollectModeIterator(it, IteratorStateCollectModeKeys)), nil
}

func BuiltinValuesFunc(c Call) (_ Object, err error) {
	if err := c.Args.CheckLen(1); err != nil {
		return nil, err
	}
	var (
		v  = c.Args.Get(0)
		it Iterator
	)
	if _, it, err = ToIterator(c.VM, v, &c.NamedArgs); err != nil {
		return
	}
	return TypedIteratorObject(TValuesIterator, CollectModeIterator(it, IteratorStateCollectModeValues)), nil
}

func BuiltinItemsFunc(c Call) (_ Object, err error) {
	if err := c.Args.CheckLen(1); err != nil {
		return nil, err
	}
	var (
		v  = c.Args.Get(0)
		it Iterator
	)
	if _, it, err = ToIterator(c.VM, v, &c.NamedArgs); err != nil {
		return
	}
	return TypedIteratorObject(TItemsIterator, CollectModeIterator(it, IteratorStateCollectModePair)), nil
}

func BuiltinCollectFunc(c Call) (_ Object, err error) {
	if err := c.Args.CheckLen(1); err != nil {
		return nil, err
	}

	var (
		o   = c.Args.Get(0)
		dst = Array{}
		h   func(e *KeyValue) Object
	)

	if oi, _ := o.(ObjectIterator); oi != nil {
		if itc, _ := oi.GetIterator().(CollectableIterator); itc != nil {
			return itc.Collect(c.VM)
		}
	}

	err = IterateObject(c.VM, o, &c.NamedArgs, func(state *IteratorState) error {
		switch state.CollectMode {
		case IteratorStateCollectModeKeys:
			h = func(e *KeyValue) Object {
				return e.K
			}
		case IteratorStateCollectModePair:
			h = func(e *KeyValue) Object {
				kv := *e
				return &kv
			}
		default:
			h = func(e *KeyValue) Object {
				return e.V
			}
		}
		return nil
	}, func(e *KeyValue) error {
		return dst.Append(c.VM, h(e))
	})
	return dst, err
}

func BuiltinIteratorInputFunc(o Object) Object {
	if IsIterator(o) {
		return o.(Iterator).Input()
	}
	return Nil
}

func BuiltinStdIOFunc(c Call) (ret Object, err error) {
	ret = Nil
	l := c.Args.Length()
	identifier := Arg{
		Name:          "indentifier",
		TypeAssertion: TypeAssertionFromTypes(TStr, TInt, TUint),
	}
	switch l {
	case 1:
		// get
		var arg = identifier

		if err = c.Args.Destructure(&arg); err != nil {
			return
		}
		switch t := arg.Value.(type) {
		case Str:
			switch t {
			case "IN":
				ret = c.VM.StdIn
			case "OUT":
				ret = c.VM.StdOut
			case "ERR":
				ret = c.VM.StdErr
			default:
				err = ErrUnexpectedArgValue.NewError("string(" + string(t) + ")")
			}
		case Int:
			switch t {
			case 0:
				ret = c.VM.StdIn
			case 1:
				ret = c.VM.StdOut
			case 2:
				ret = c.VM.StdErr
			default:
				err = ErrUnexpectedArgValue.NewError("int(" + t.ToString() + ")")
			}
		case Uint:
			switch t {
			case 0:
				ret = c.VM.StdIn
			case 1:
				ret = c.VM.StdOut
			case 2:
				ret = c.VM.StdErr
			default:
				err = ErrUnexpectedArgValue.NewError("uint(" + t.ToString() + ")")
			}
		}
	case 2:
		var code = -1
		var codeArg = identifier
		if err = c.Args.DestructureValue(&codeArg); err != nil {
			return
		}
		switch t := codeArg.Value.(type) {
		case Str:
			switch t {
			case "IN":
				code = 0
			case "OUT":
				code = 1
			case "ERR":
				code = 2
			default:
				err = ErrUnexpectedArgValue.NewError("string(" + string(t) + ")")
			}
		case Int:
			switch t {
			case 0, 1, 2:
				code = int(t)
			default:
				err = ErrUnexpectedArgValue.NewError("int(" + t.ToString() + ")")
			}
		case Uint:
			switch t {
			case 0, 1, 2:
				code = int(t)
			default:
				err = ErrUnexpectedArgValue.NewError("uint(" + t.ToString() + ")")
			}
		}

		switch code {
		case 0:
			var v = &Arg{
				Name:          "in",
				TypeAssertion: TypeAssertionFromTypes(TReader),
			}
			if err = c.Args.DestructureValue(v); err != nil {
				return
			}
			c.VM.StdIn = NewStackReader(v.Value.(Reader))
		case 1, 2:
			var v = &Arg{
				Name:          "out",
				TypeAssertion: TypeAssertionFromTypes(TWriter),
			}
			if err = c.Args.DestructureValue(v); err != nil {
				return
			}
			if code == 1 {
				c.VM.StdOut = NewStackWriter(v.Value.(Writer))
			} else {
				c.VM.StdErr = NewStackWriter(v.Value.(Writer))
			}
		}
	// set
	default:
		err = ErrWrongNumArguments.NewError(fmt.Sprintf("want=1|2 got=%d", l))
	}
	return
}

func BuiltinPushWriterFunc(c Call) (ret Object, err error) {
	if c.Args.Length() == 0 {
		buf := &Buffer{}
		c.VM.StdOut.Push(buf)
		return buf, nil
	}

	if err := c.Args.CheckMaxLen(1); err != nil {
		return nil, err
	}

	arg := c.Args.Get(0)
	if arg == Nil {
		arg = DiscardWriter
	}
	if w, ok := arg.(Writer); ok {
		c.VM.StdOut.Push(w)
		return w, nil
	}

	return nil, NewArgumentTypeError(
		"1st",
		"writer",
		arg.Type().Name(),
	)
}

func BuiltinPopWriterFunc(c Call) (ret Object, err error) {
	return c.VM.StdOut.Pop(), nil
}

func BuiltinOBStartFunc(c Call) (ret Object, err error) {
	return BuiltinPushWriterFunc(Call{VM: c.VM, Args: Args{Array{&Buffer{}}}})
}

func BuiltinOBEndFunc(c Call) (ret Object, err error) {
	return c.VM.StdOut.Pop(), nil
}

func BuiltinFlushFunc(c Call) (Object, error) {
	return c.VM.StdOut.Flush()
}

func BuiltinWrapFunc(c Call) (ret Object, err error) {
	if err = c.Args.CheckMinLen(1); err != nil {
		return
	}
	caller := c.Args.Shift()
	if !Callable(caller) {
		err = ErrNotCallable.NewError("1st arg")
	}
	return &CallWrapper{
		Caller:    caller.(CallerObject),
		Args:      c.Args.Copy().(Args),
		NamedArgs: c.NamedArgs.UnreadPairs(),
	}, nil
}

func BuiltinTypeOfFunc(c Call) (_ Object, err error) {
	if err = c.Args.CheckLen(1); err != nil {
		return
	}

	return c.VM.ResolveType(c.Args.Get(0).Type()), nil
}

func BuiltinBinaryOperatorFunc(c Call) (ret Object, err error) {
	var (
		op = &Arg{
			Name: "Op",
			TypeAssertion: new(TypeAssertion).
				AcceptHandler("BinaryOperatorType", func(v Object) (ok bool) {
					_, ok = v.(BinaryOperatorType)
					return
				}),
		}
		left = &Arg{
			Name: "left",
		}
		right = &Arg{
			Name: "right",
		}
	)

	if err = c.Args.Destructure(op, left, right); err != nil {
		return
	}

	opType := op.Value.(BinaryOperatorType)

	// Dispatch to the operand's per-operator ObjectWith{Op}BinOperator
	// implementation (op_api.go). `in` dispatches on the right operand.
	if r, e, handled := binOpObject(c.VM, opType, left.Value, right.Value); handled {
		return r, e
	}
	if opType.Token() == token.Same {
		return binSameFallback(c.VM, left.Value, right.Value)
	}
	if opType.Token() == token.Ain {
		return binAinFallback(c.VM, left.Value, right.Value)
	}
	err = NewOperandTypeError(opType.Token().String(), left.Value.Type().Name(), right.Value.Type().Name())
	return
}

func BuiltinSelfAssignOperatorFunc(c Call) (ret Object, err error) {
	var (
		op = &Arg{
			Name: "Op",
			TypeAssertion: new(TypeAssertion).
				AcceptHandler("SelfAssignOperatorType", func(v Object) (ok bool) {
					_, ok = v.(SelfAssignOperatorType)
					return
				}),
		}
		left = &Arg{
			Name: "left",
		}
		right = &Arg{
			Name: "right",
		}
	)

	if err = c.Args.Destructure(op, left, right); err != nil {
		return
	}

	opType := op.Value.(SelfAssignOperatorType)

	// Dispatch to the operand's per-operator ObjectWith{Op}SelfAssignOperator
	// implementation (op_api.go); when unhandled, fall back to the binary
	// operator so `x op= y` runs as `x = x op y`.
	if r, e, handled := selfAssignOpObject(c.VM, opType, left.Value, right.Value); handled {
		return r, e
	}
	c.Args = Args{{BinaryOperatorType(opType), left.Value, right.Value}}
	return c.VM.Builtins.Call(BuiltinBinaryOperator, c)
}

// BuiltinUnaryOperatorFunc is the default handler of gad.unOp: it dispatches to
// the operand's per-operator ObjectWith{Op}UnaryOperator implementation
// (unOpObject). The logical NOT operator (`!`) is universal — any value that
// does not implement UnOpNot falls back to its truthiness.
func BuiltinUnaryOperatorFunc(c Call) (ret Object, err error) {
	var (
		op = &Arg{
			Name: "Op",
			TypeAssertion: new(TypeAssertion).
				AcceptHandler("UnaryOperatorType", func(v Object) (ok bool) {
					_, ok = v.(UnaryOperatorType)
					return
				}),
		}
		operand = &Arg{
			Name: "operand",
		}
	)

	if err = c.Args.Destructure(op, operand); err != nil {
		return
	}

	opType := op.Value.(UnaryOperatorType)

	if r, e, handled := unOpObject(c.VM, opType, operand.Value); handled {
		return r, e
	}
	if opType.Token() == token.Not {
		return Bool(operand.Value.IsFalsy()), nil
	}
	err = ErrType.NewError(
		"invalid type for unary '" + opType.Token().String() + "': '" +
			operand.Value.Type().Name() + "'")
	return
}

// resourceHookMethod returns a resource's `with`-protocol hook (a bound `enter`
// or `exit` Gad method) when the resource defines one, so gad.enter / gad.exit
// can invoke it. Used for Gad objects (e.g. class instances) that provide the
// hooks as methods rather than the Go ObjectEnter/ObjectExit interfaces.
func resourceHookMethod(resource Object, name string) (CallerObject, bool) {
	if mh, ok := resource.(interface {
		GetMethod(string) CallerObject
	}); ok {
		if m := mh.GetMethod(name); m != nil {
			return m, true
		}
	}
	return nil, false
}

// BuiltinEnterFunc implements gad.enter(resource), the entry half of a `with`
// block: it runs the resource's Enter hook — the Go ObjectEnter interface or, for
// Gad objects, an `enter()` method. A resource with neither is a no-op. Returns
// the resource so it can be used directly.
func BuiltinEnterFunc(c Call) (ret Object, err error) {
	var resource = &Arg{Name: "resource"}
	if err = c.Args.Destructure(resource); err != nil {
		return
	}
	r := resource.Value
	if e, ok := r.(ObjectEnter); ok {
		if err = e.Enter(c.VM); err != nil {
			return
		}
		return r, nil
	}
	if m, ok := resourceHookMethod(r, "enter"); ok {
		if _, err = DoCall(m, Call{VM: c.VM}); err != nil {
			return
		}
	}
	return r, nil
}

// BuiltinExitFunc implements gad.exit(resource, err), the exit half of a `with`
// block: it runs the resource's Exit hook — the Go ObjectExit interface or, for
// Gad objects, an `exit(err)` method — passing any error raised in the block (nil
// on normal exit). A resource with neither is a no-op.
func BuiltinExitFunc(c Call) (ret Object, err error) {
	var (
		resource = &Arg{Name: "resource"}
		errArg   = &Arg{Name: "err"}
	)
	if err = c.Args.Destructure(resource, errArg); err != nil {
		return
	}
	r := resource.Value
	if x, ok := r.(ObjectExit); ok {
		var blockErr error
		if e, ok := errArg.Value.(error); ok {
			blockErr = e
		}
		return x.Exit(c.VM, blockErr)
	}
	if m, ok := resourceHookMethod(r, "exit"); ok {
		return DoCall(m, Call{VM: c.VM, Args: Args{Array{errArg.Value}}})
	}
	return Nil, nil
}

func BuiltinCastFunc(c Call) (ret Object, err error) {
	if err = c.Args.CheckLen(2); err != nil {
		return
	}

	var (
		typ = &Arg{
			Name: "toType",
			TypeAssertion: NewTypeAssertion(TypeAssertionHandlers{
				"objectType": IsType,
			}),
		}
		obj = &Arg{
			TypeAssertion: NewTypeAssertion(TypeAssertionHandlers{
				"objector": IsObjector,
			}),
		}
	)
	if err = c.Args.Destructure(typ, obj); err != nil {
		return
	}

	switch o := obj.Value.(type) {
	case *ClassInstance:
		return o.CastTo(c.VM, typ.Value.(ObjectType))
	default:
		err = ErrIncompatibleCast.NewError(fmt.Sprintf("from %v to %v", o.Type().Name(), typ.Value.Type().Name()))
	}
	return
}

// BuiltinMethodFromArgsFunc implements `gad.methodFromArgs(target, ...args)`: it
// resolves the method currently registered on target that a call with the given
// arguments would dispatch to, returning that caller (or nil if none matches).
//
// Each argument after target may be a value — in which case its type is used —
// or an ObjectType, used directly; so a signature can be described by example
// values (`methodFromArgs(f, 1, "x")`) or by type names (`methodFromArgs(f, int,
// str)`). It underpins the `$old` override parameter, which captures the method
// being overridden before the override replaces it.
func BuiltinMethodFromArgsFunc(c Call) (ret Object, err error) {
	if err = c.Args.CheckMinLen(1); err != nil {
		return Nil, err
	}

	// The target may be a MethodCaller (a func with methods) or a class member
	// that carries its own dispatcher (ClassMethod / ClassProperty /
	// ClassConstructor expose it via GetFuncSpec).
	var mc interface {
		CallerMethodOfArgsTypes(types ObjectTypeArray) CallerObject
	}
	switch t := c.Args.GetOnly(0).(type) {
	case MethodCaller:
		mc = t
	case interface{ GetFuncSpec() *FuncSpec }:
		mc = t.GetFuncSpec()
	default:
		return Nil, ErrType.NewError("target " + ReprQuote(t.Type().Name()) + " has no methods")
	}

	var (
		l     = c.Args.Length()
		types = make(ObjectTypeArray, 0, l-1)
	)
	for i := 1; i < l; i++ {
		arg := c.Args.GetOnly(i)
		if t, isType := arg.(ObjectType); isType {
			types = append(types, t)
		} else {
			types = append(types, c.VM.ResolveType(arg.Type()))
		}
	}

	if co := mc.CallerMethodOfArgsTypes(types); co != nil {
		return co, nil
	}
	return Nil, nil
}

func BuiltinAddMethodFunc(c Call) (ret Object, err error) {
	if err := c.Args.CheckMinLen(2); err != nil {
		return Nil, err
	}

	var (
		target = &Arg{
			Name:          "target",
			TypeAssertion: NewTypeAssertion(TypeAssertions(WithMethodAdder())),
		}

		override  bool
		override_ = &NamedArgVar{
			Name: "override",
			TypeAssertion: NewTypeAssertion(TypeAssertionHandlers{
				"bool": func(v Object) (ok bool) {
					override, ok = ToGoBool(v)
					return
				},
			}),
		}
	)

	if err := c.NamedArgs.Get(override_); err != nil {
		return Nil, err
	}

	err = c.Args.DestructureVarMinCb(1, func(i int, arg Object) (err error) {
		// a builtin type of the process (reached by an instance's type): the
		// VM's copy of it — a method added never another VM's
		if c.VM != nil {
			switch tt := target.Value.(type) {
			case *BuiltinObjType:
				target.Value = c.VM.ResolveType(tt)
			case *Type:
				// the process's: the VM's copy, made now (OwnType)
				own, err := c.VM.OwnType(tt)
				if err != nil {
					return err
				}
				target.Value = own
			}
		}
		// an object of the process (not the VM's copy: a type with no id of
		// its own, gad.Class…): never given a method by a VM's program
		if c.VM != nil && IsProcessObject(target.Value) {
			return ErrNotIndexAssignable.NewError("a method of " + target.Value.ToString() +
				": it is of the process, every VM's (a VM adds methods to its copies and its own objects)")
		}
		// `met G[K, V](…)`: a method of the instances of the generic G
		if ga, ok := target.Value.(genericMethodAdder); ok {
			if cf := genericCallee(arg); cf != nil && ga.addGenericMethod(cf) {
				return nil
			}
		}
		if err = SplitCaller(c.VM, arg, func(co CallerObject, types ParamsTypes) (err error) {
			return target.Value.(MethodAdder).AddMethodByTypes(c.VM, types, co, override, nil)
		}); err != nil {
			err = ErrArgument.Wrapf(err, "argument %d'st", i+1)
		}
		return
	}, target)

	if err == nil {
		ret = target.Value
	}
	return
}

func BuiltinRawCallerFunc(c Call) (ret Object, err error) {
	if err = c.Args.CheckLen(1); err != nil {
		return
	}

	var (
		obj = &Arg{
			Name: "caller",
			TypeAssertion: NewTypeAssertion(TypeAssertionHandlers{
				"caller": Callable,
			}),
		}
	)

	if err = c.Args.Destructure(obj); err != nil {
		return
	}
	switch t := obj.Value.(type) {
	case MethodCaller:
		return t.CallerMethodDefault(), nil
	}
	return obj.Value, nil
}

func BuiltinReprFunc(c Call) (_ Object, err error) {
	if err = c.Args.CheckLen(1); err != nil {
		return
	}

	var (
		arg = c.Args.Get(0)
	)

	var (
		w  bytes.Buffer
		ps = NewPrinterState(c.VM, &w,
			PrinterStateWithContext(c.Context),
			PrinterStateWithOptionsFromNamedArgs(&c.NamedArgs))
	)

	ps.IsRepr = true

	err = Print(ps, arg)
	if err != nil {
		return
	}

	return Str(w.String()), nil
}

func BuiltinUserDataFunc(c Call) (_ Object, err error) {
	if err = c.Args.CheckLen(1); err != nil {
		return
	}

	var arg = c.Args.Get(0)
	if ud, _ := arg.(UserDataStorage); ud == nil {
		return Nil, NewArgumentTypeError(
			strconv.Itoa(1),
			"UserDataStorage",
			arg.Type().Name(),
		)
	} else {
		return ud.UserData(), nil
	}
}

func BuiltinToArrayFunc(c Call) (_ Object, err error) {
	var arr Array
	err = c.Args.WalkE(func(i int, arg Object) (err error) {
		switch t := arg.(type) {
		case Array:
			if i == 0 {
				arr = t
			} else {
				if c.VM != nil && !c.VM.chargeTimes(slotSize, int64(len(t))) {
					return ErrAllocLimit
				}
				arr = append(arr, t...)
			}
		default:
			// The generic iterator path reuses a single *KeyValue (it yields
			// &state.Entry each step), so the entry must be copied before it is
			// retained or every element would alias the final value.
			err = ItemsOfCb(c.VM, &c.NamedArgs, func(kv *KeyValue) error {
				kv2 := *kv
				arr = append(arr, &kv2)
				return nil
			}, arg)
		}
		return
	})
	return arr, err
}
