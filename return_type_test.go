package gad_test

import (
	"testing"

	. "github.com/gad-lang/gad"
	"github.com/stretchr/testify/require"
)

// The return type of a function is the `::` cast of what it returns.

const retTable = "interface Table { columns array, total int }\n"

// returnRefused runs src: the value returned is refused.
func returnRefused(t *testing.T, src string) {
	t.Helper()
	bb := NewBuiltins()
	res, err := Compile(NewSymbolTable(bb.NameSet), []byte(src), CompileOptions{})
	require.NoError(t, err, src)
	_, err = NewVM(bb.Build(), res.Bytecode).Run()
	require.ErrorIs(t, err, ErrIncompatibleAssign, src)
}

func TestReturnTypeChecked(t *testing.T) {
	ok := func(src string, want Object) {
		t.Helper()
		testExpectRun(t, src, nil, want)
	}
	fails := func(src string) { t.Helper(); returnRefused(t, src) }

	// every form of a function
	ok(`f := func(a) <int> { return a }; return f(1)`, Int(1))
	fails(`f := func(a) <int> { return a }; f("x")`)
	fails(`f := func(a) <int> => a; f("x")`)
	fails(`f := (a) <int> => a; f("x")`)
	fails(`f := (a) <int> => { a }; f("x")`)
	testExpectRun(t, `func f(a) <int> { return a }; try { f("x") } catch { return "refused" }`, nil, Str("refused"))
	fails(`f := {g(a) <int> : a}; f.g("x")`)
	fails(`m := func g { (a int) <int> => a; (a str) <int> => a }; m("x")`)
	ok(`m := func g { (a int) <int> => a; (a str) <str> => a }; return [m(1), m("x")]`, Array{Int(1), Str("x")})

	// an interface, by value, as `:: Table`
	ok(retTable+`f := () <Table> => ({columns: [], total: 3}); return f().total`, Int(3))
	fails(retTable + `f := () <Table> => ({columns: []}); f()`)

	// a union; a name, a list
	ok(`f := func(a) <int|str> => a; return [f(1), f("x")]`, Array{Int(1), Str("x")})
	fails(`f := func(a) <int|str> => a; f(1.5)`)
	fails(`f := func(a) <x int> => a; f("x")`)
	ok(`f := func(a) <any> => a; return f(nil)`, Nil)

	// the type is the one of where the function is, not a param of its name
	ok(`f := func(str) <str> => str; return f("a")`, Str("a"))
	fails(`f := func(int) <int> => int; f("a")`)
	fails(`f := func(a) <int> { int := str; return a }; f("a")`)

	// a class, its own methods and properties
	ok(`class P { x int; methods { me() <P> => this; bad() <P> => 1 } }; return P(; x=2).me().x`, Int(2))
	fails(`class P { x int; methods { bad() <P> => 1 } }; P(; x=2).bad()`)
	fails(`prop y <int> => "s"; y()`)
}

func TestReturnTypeExits(t *testing.T) {
	fails := func(src string) { t.Helper(); returnRefused(t, src) }
	// no value: nil
	fails(`f := func() <int> { return }; f()`)
	fails(`f := func() <int> { }; f()`)
	fails(`f := func(a) <int> { if a { return 1 } }; f(false)`)
	testExpectRun(t, `f := func(a) <int> { if a { return 1 } else { return 2 } }; return [f(true), f(false)]`,
		nil, Array{Int(1), Int(2)})
	// `return = x`: what x is when it ends
	fails(`f := func(x) <int> { return = x; x = "s" }; f(1)`)
	testExpectRun(t, `f := func(x) <int> { return = x; x++ }; return f(1)`, nil, Int(2))

	// caught by the function's own try, as `return x :: T`; its finally runs
	testExpectRun(t, `f := func() <int> { try { return "x" } catch { return 7 } }; return f()`, nil, Int(7))
	testExpectRun(t, `n := 0; f := func() <int> { try { return "x" } finally { n++ } }
try { f() } catch err { return [n, err.name] }`, nil, Array{Int(1), Str("ErrIncompatibleAssign")})
	testExpectRun(t, `n := 0; f := func() <int> { try { return 5 } finally { n++ } }; return [f(), n]`,
		nil, Array{Int(5), Int(1)})

	// after the defers, which may change it
	testExpectRun(t, `f := func() <int> { defer { $ret = 9 }; return "x" }; return f()`, nil, Int(9))
	fails(`f := func() <int> { defer { $ret = "x" }; return 9 }; f()`)

	// a match's `return` is its value, not the function's
	testExpectRun(t, `f := func(a) <int> { s := match a { 1 { return "one" }; else { return "o" } }; return len(s) }; return f(1)`,
		nil, Int(3))

	// called from Go's code (a callback of a builtin)
	fails(`map([1], (v, k) <str> => v)::array; for x in map([1], (v, k) <str> => v) { }`)
}

func TestReturnTypeNullable(t *testing.T) {
	fails := func(src string) {
		t.Helper()
		testExpectRun(t, retTable+"try { "+src+" } catch err { return err.message }\nreturn \"accepted\"",
			nil, Str("return of a function: ‹str› is not assignable to ‹Table?›"))
	}
	testExpectRun(t, retTable+`f := (a) <Table?> => a; return [f(nil), f({columns: [], total: 1}).total]`,
		nil, Array{Nil, Int(1)})
	fails(`f := (a) <Table?> => a; f("x")`)

	for _, ret := range []string{"int?", "int | str?", "x? int", "x? int|str"} {
		testExpectRun(t, `f := func(a) <`+ret+`> { if a { return a } }; return [f(1), f(nil)]`, nil, Array{Int(1), Nil})
		testExpectRun(t, `f := func(a) <`+ret+`> => a; try { f(1.5) } catch { return "refused" }`, nil, Str("refused"))
	}
	testExpectRun(t, `f := func[T number](v T) <T?> => v > 1 ? v : nil; return [f(1), f(2)]`, nil, Array{Nil, Int(2)})
	testExpectRun(t, `f := func(a) <[]int?> => a; return [f(nil), len(f([1]))]`, nil, Array{Nil, Int(1)})

	// as it is written
	testExpectRun(t, `return [(func() <int?> {}).@ret, (func() <int|str?> {}).@ret, (func() <x? int, y str> {}).@ret]`,
		nil, Array{Str("<int?>"), Str("<int|str?>"), Str("<x? int, y str>")})
}

func TestReturnTypeGenerics(t *testing.T) {
	testExpectRun(t, `f := func[T number](v T) <T> => v; return [f(1), f(1.5)]`, nil, Array{Int(1), Float(1.5)})
	testExpectRun(t, `func first[T](xs []T) <T> => xs[0]; return first([3, 4])`, nil, Int(3))
	testExpectRun(t, `f := func[T number](v T) <T> => "x"; try { f(1) } catch err { return err.name }`,
		nil, Str("ErrIncompatibleAssign"))
	testExpectRun(t, `f := func[T](v) <T> => v; try { f[int]("x") } catch err { return err.name }`,
		nil, Str("ErrIncompatibleAssign"))
	testExpectRun(t, `keysOf := func[K, V](it iterable[K, V]) <iterator[K, K]> => keys(it); return len(collect(keysOf({a: 1})))`,
		nil, Int(1))
}

// A function calling itself last still takes one frame.
func TestReturnTypeTailCall(t *testing.T) {
	testExpectRun(t, `var sum; sum = func(n, acc) <int> { if n == 0 { return acc }; return sum(n-1, acc+n) }; return sum(100000, 0)`,
		nil, Int(5000050000))
	testExpectRun(t, `var f; f = func(n) <int> { if n == 0 { return "x" }; return f(n-1) }; try { f(5000) } catch err { return err.name }`,
		nil, Str("ErrIncompatibleAssign"))
}

// A function declaring no type, or any, runs what it ran before.
func TestReturnTypeUncheckedBytecode(t *testing.T) {
	for _, ret := range []string{"", "<any>", "<x any>"} {
		res, err := Compile(NewSymbolTable(NewBuiltins().NameSet), []byte("return func(a) "+ret+" { return a }"), CompileOptions{})
		require.NoError(t, err)
		for _, c := range res.Bytecode.Constants {
			if f, ok := c.(*CompiledFunction); ok {
				IterateInstructions(f.Instructions, func(_ int, op Opcode, _ []int, _ int) bool {
					require.NotEqual(t, OpCheckReturn, op, ret)
					return true
				})
			}
		}
	}
}

func TestReturnTypeSeveral(t *testing.T) {
	const pre = "interface Table { total int }\nclass Point { x int }\n"
	msg := func(src, want string) {
		t.Helper()
		testExpectRun(t, pre+"try { "+src+" } catch err { return err.message }\nreturn \"accepted\"", nil, Str(want))
	}
	testExpectRun(t, pre+`f := func(n) <tb? Table, p Point> { return n ? {total: n} : nil, Point(; x=n) }
a, p := f(0); b, q := f(2); return [a, p.x, b.total, q.x]`, nil, Array{Nil, Int(0), Int(2), Int(2)})
	testExpectRun(t, `f := func() <int?, str> => [nil, "a"]; return f()`, nil, Array{Nil, Str("a")})

	const p = "return of a function: "
	msg(`f := func() <tb? Table, p Point> { return nil, 2 }; f()`, p+"2nd (p): ‹int› is not assignable to ‹Point›")
	msg(`f := func() <tb? Table, p Point> { return 1, Point() }; f()`, p+"1st (tb): ‹int› is not assignable to ‹Table?›")
	msg(`f := func() <int, str> { return 1, 2 }; f()`, p+"2nd: ‹int› is not assignable to ‹str›")
	msg(`f := func() <int, str> { return 1, "a", 3 }; f()`, p+"2 values expected (<int, str>), found 3")
	msg(`f := func() <int, str> { return 1 }; f()`, p+"2 values expected (<int, str>), found ‹int›")
	msg(`f := func() <int, str> { return }; f()`, p+"2 values expected (<int, str>), found ‹nil›")
	msg(`f := func() <tb Table> { return 1 }; f()`, p+"(tb): ‹int› is not assignable to ‹Table›")
}

func TestReturnTypeForms(t *testing.T) {
	for src, want := range map[string]string{
		`f := func() <tb int?> {}`:     "the `?` of a named return goes after its name",
		`f := func() <tb? int?> {}`:    "the `?` of a named return goes after its name",
		`f := func() <int?|str> {}`:    "the `?` of a union goes after its last type",
		`f := func() <int, p str> {}`:  "a return list names all its values or none",
		`f := func() <p str, int?> {}`: "a return list names all its values or none",
	} {
		_, err := Compile(NewSymbolTable(NewBuiltins().NameSet), []byte(src), CompileOptions{})
		require.ErrorContains(t, err, want, src)
	}
}

// `x? T`: a param that takes nil too.
func TestParamNullable(t *testing.T) {
	testExpectRun(t, `f := func(x? int) => x; return [f(nil), f(1)]`, nil, Array{Nil, Int(1)})
	testExpectRun(t, `f := (a str, x? int|str, *r? []int) => [x, len(r)]; return [f("", nil, nil, [1]), f("", "b")]`,
		nil, Array{Array{Nil, Int(2)}, Array{Str("b"), Int(0)}})
	testExpectRun(t, `f := func(x? int) => x; try { f("a") } catch err { return err.message }`,
		nil, Str("invalid type for argument '1st (x)': expected int?, found str"))
	testExpectRun(t, `f := func(; x? int = 1) => x; return [f(), f(; x=nil), f(; x=2)]`, nil, Array{Int(1), Nil, Int(2)})
	testExpectRun(t, "f := func(x? int\n y? str) => [x, y]; return f(nil, nil)", nil, Array{Nil, Nil})
	testExpectRun(t, `f := func[T number](v? T) <T?> => v; return [f(nil), f(2)]`, nil, Array{Nil, Int(2)})
	// the overloads: nil goes to the one taking it
	testExpectRun(t, `m := func g { (a? int) => "int?"; (a str) => "str" }; return [m(nil), m(1), m("")]`,
		nil, Array{Str("int?"), Str("int?"), Str("str")})
	// a ternary in the parentheses is still one
	testExpectRun(t, `a := true; b := 1; c := 2; f := (x) => x; return [f(a ? b : c), (a ? b : c), f(a ? {k: b}.k : c)]`, nil, Array{Int(1), Int(1), Int(1)})
}

func TestReturnTypeSkipFlag(t *testing.T) {
	bb := NewBuiltins()
	res, err := Compile(NewSymbolTable(bb.NameSet), []byte(`f := func(a) <int> => a; g := func() <int, str> { return 1 }
return [f("x"), g()]`), CompileOptions{})
	require.NoError(t, err)
	_, err = NewVM(bb.Build(), res.Bytecode).RunOpts(&RunOpts{})
	require.ErrorContains(t, err, "‹str› is not assignable to ‹int›")
	got, err := NewVM(bb.Build(), res.Bytecode).RunOpts(&RunOpts{Flags: RunFlagSkipReturnTypeCheck})
	require.NoError(t, err)
	require.Equal(t, Array{Str("x"), Int(1)}, got)
}

func BenchmarkReturnType(b *testing.B) {
	for _, c := range []struct {
		name, ret string
		flags     RunFlags
	}{{"none", "", 0}, {"int", "<int>", 0}, {"int-skip", "<int>", RunFlagSkipReturnTypeCheck}} {
		b.Run(c.name, func(b *testing.B) {
			bb := NewBuiltins()
			res, err := Compile(NewSymbolTable(bb.NameSet), []byte(`var fib; fib = func(n) `+c.ret+` { if n < 2 { return n }; return fib(n-1) + fib(n-2) }; return fib(20)`), CompileOptions{})
			require.NoError(b, err)
			for i := 0; i < b.N; i++ {
				if _, err := NewVM(bb.Build(), res.Bytecode).RunOpts(&RunOpts{Flags: c.flags}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
