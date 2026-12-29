package gad_test

import (
	"testing"

	. "github.com/gad-lang/gad"
	"github.com/stretchr/testify/require"
)

// A function header is a type, by its value: `Rows := <(…) <…>>`, `fn :: Rows`.
func TestFuncTypeNamed(t *testing.T) {
	const rows = "Rows := <(offset int, limit int) <array>>\n"
	run := func(src string, want Object) {
		t.Helper()
		testExpectRun(t, src, nil, want)
	}
	fails := func(src, msg string) {
		t.Helper()
		expectErrHas(t, src, newOpts(), msg)
	}

	// the cast, what it is given back
	run(rows+`f := (offset int, limit int) <array> => [offset, limit]
	return (f :: Rows)(1, 2)`, Array{Int(1), Int(2)})
	run(`const Rows = <(offset int, limit int) <array>>
	f := (offset, limit) => [limit]
	return (f :: Rows)(1, 2)`, Array{Int(2)})
	// written in place
	run(`f := (a) => a; return (f :: <(int)>)(3)`, Int(3))
	// a field, a param, a return, a var, a class field, an array's items
	run(rows+`interface T { rows Rows }
	t := {rows: (a, b) => [a+b]} :: T
	return t.rows(1, 2)`, Array{Int(3)})
	run(rows+`f := (r Rows) => r(1, 2); return f((a, b) => [b])`, Array{Int(2)})
	run(rows+`f := () <Rows> => (a, b) => [a]; return f()(1, 2)`, Array{Int(1)})
	run(rows+`class C { fields { r Rows } }
	return C(; r=(a, b) => [a]).r(5, 6)`, Array{Int(5)})
	run(rows+`x := [(a, b) => [1]] :: []Rows; return len(x)`, Int(1))
	run(rows+`U := type <Rows|str>
	n := 0
	for v in ["", (a, b) => [], 1] { try { v :: U; n++ } catch {} }
	return n`, Int(2))

	// refused, saying why, by the name of the type
	fails(rows+`return 1 :: Rows`, "‹int› is not assignable to ‹Rows›: it is not a function")
	fails(rows+`return (() => []) :: Rows`, "is not assignable to ‹Rows›: it takes 0 parameters, not 2")
	fails(rows+`return ((a) => []) :: Rows`, "it takes 1 parameter, not 2")
	fails(rows+`return ((a int, b str) => []) :: Rows`, "its 2nd parameter (limit) takes ‹str›, not ‹int›")
	fails(rows+`return ((a, b) <str> => "") :: Rows`, "it returns ‹str›, not ‹array›")
	fails(`return ((a str) => a) :: <(int)>`, "is not assignable to ‹<(_ int)>›: its 1st parameter takes ‹str›, not ‹int›")
	fails(rows+`f := (r Rows) => 1; return f((a) => a)`, "Rows")
	fails(rows+`f := () <Rows> => (a) => a; return f()`, "it takes 1 parameter, not 2")
	fails(rows+`interface T { rows Rows }; return {rows: (a str, b) => []} :: T`, "is not assignable to ‹T›")
}

// The types a header compares, and those it cannot tell.
func TestFuncTypeTypes(t *testing.T) {
	fits := func(decl, header, fn string, want bool) {
		t.Helper()
		src := decl + "\nT := " + header + "\ntry { (" + fn + ") :: T; return true } catch { return false }"
		testExpectRun(t, src, nil, Bool(want))
	}
	const table = "interface Table { columns array }; interface Other { rows array }; enum Size { S, M }; class A {}; class B { *A; }"

	// params: the function takes all the header gives
	fits(``, `<(v int)>`, `(v int|str) => v`, true)
	fits(``, `<(v int|str)>`, `(v int) => v`, false)
	fits(``, `<(v any)>`, `(v int) => v`, true)
	fits(``, `<(v? int)>`, `(v int) => v`, false)
	fits(``, `<(v? int)>`, `(v? int) => v`, true)
	fits(table, `<(v Table)>`, `(v Table) => v`, true)
	fits(table, `<(v str)>`, `(v Table) => v`, false)
	fits(table, `<(v Table)>`, `(v Other) => v`, true) // told by value only
	fits(table, `<(v dict)>`, `(v Table) => v`, true)
	fits(table, `<(v Size)>`, `(v Size) => v`, true)
	fits(table, `<(v Size)>`, `(v A) => v`, false)
	fits(``, `<(v number)>`, `(v number) => v`, true)
	fits(``, `<(v str)>`, `(v number) => v`, false)

	// the return: all the function returns is taken by the header
	fits(``, `<() <int>>`, `() => 1`, true)
	fits(``, `<()>`, `() <int> => 1`, true)
	fits(``, `<() <int>>`, `() <any> => 1`, true)
	fits(``, `<() <int|str>>`, `() <int> => 1`, true)
	fits(``, `<() <int>>`, `() <int?> => 1`, false)
	fits(``, `<() <int?>>`, `() <int> => 1`, true)
	fits(table, `<() <Table>>`, `() <Table> => 1`, true)
	fits(table, `<() <Table>>`, `() <str> => "x"`, false)
	fits(table, `<() <Table>>`, `() <array> => []`, false)
	fits(table, `<() <Table>>`, `() <dict> => {}`, true)
	fits(table, `<() <A>>`, `() <B> => B()`, true)
	fits(table, `<() <B>>`, `() <A> => A()`, false)
	fits(``, `<() <array>>`, `() <[]int> => []`, true)
	fits(``, `<() <str>>`, `() <[]int> => []`, false)
	fits(``, `<() <[]int>>`, `() <array> => []`, true)
	fits(``, `<() <a int, b str>>`, `() <int, str> => [1, "a"]`, true)
	fits(``, `<() <a int, b str>>`, `() <int, int> => [1, 2]`, false)
	fits(``, `<() <a int, b str>>`, `() <int> => 1`, false)
	fits(``, `<() <array>>`, `() <int, str> => [1, "a"]`, true)

	// a function type in one: what it returns, what it takes
	fits(``, `<(f <() <int>>)>`, `(f <() <int>>) => f`, true)
	fits(`F := <(int)>`, `<() <F>>`, `() <str> => ""`, false)

	// type parameters: their constraint
	fits(``, `<[T number](v T) <T>>`, `func[T number](v T) <T> => v`, true)
}

// A function of several methods: one of them is of the header.
func TestFuncTypeMethods(t *testing.T) {
	const decl = `func f(a int) <int> => a
	met f(a str, b str) <str> => a
	`
	testExpectRun(t, decl+`return (f :: <(int) <int>>)(2)`, nil, Int(2))
	testExpectRun(t, decl+`return (f :: <(str, str) <str>>)("x", "y")`, nil, Str("x"))
	expectErrHas(t, decl+`T := <(bool)>; return f :: T`, newOpts(), "none of its 2 methods is of T")
	// a method of a union is one signature
	testExpectRun(t, `func f(a int|str) => a
	met f() => 0
	return (f :: <(int|str)>)("x")`, nil, Str("x"))
	// a builtin that declares nothing
	testExpectRun(t, `return implements(len, <(any)>)`, nil, True)
}

// implements and meti compare the types too, and take a header.
func TestFuncTypeImplements(t *testing.T) {
	testExpectRun(t, `return [
		implements((a int) => a, <(int)>),
		implements((a str) => a, <(int)>),
		implements((a str) => a, meti { (int) }),
		implements((a) => a, meti { (int) }),
		implements(() <str> => "", meti { () <int> }),
	]`, nil, Array{True, False, False, True, False})
	expectErrHas(t, `meti M { (a int) <str> }; return ((a int) <int> => a) :: M`, newOpts(),
		"is not assignable to ‹M›: it returns ‹int›, not ‹str›")
}

// The types a header names are those of where it is written, whoever checks it.
func TestFuncTypeCells(t *testing.T) {
	const table = `interface Table { columns array }`
	for name, src := range map[string]string{
		"returned": `mk := func() { x := 1; ` + table + `; T := <() <Table>>; return T }
			T := mk()
			check := func(a, b, c) { return a :: T }`,
		"meti": `mk := func() { x := 1; ` + table + `; meti T { () <Table> }; return T }
			T := mk()
			check := func(a, b, c) { return a :: T }`,
		"array": `mk := func() { x := 1; ` + table + `; T := <() <[]Table>>; return T }
			T := mk()
			check := func(a, b, c) { return a :: T }`,
		"field": `mk := func() { x := 1; ` + table + `; interface F { fn <() <Table>> }; return F }
			F := mk()
			check := func(a, b, c) { return {fn: a} :: F }`,
		"method": `mk := func() { x := 1; ` + table + `; interface F { fn() <Table> }; return F }
			F := mk()
			check := func(a, b, c) { return {fn: a} :: F }`,
		"param": `x := 1; ` + table + `
			check := func(a <() <Table>>, b, c) { return a }`,
		"nested param": `mk := func() { x := 1; ` + table + `; return func(a <() <Table>>, b, c) { return a } }
			check := mk()`,
	} {
		t.Run(name, func(t *testing.T) {
			testExpectRun(t, src+`
			n := []
			for f in [() <dict> => {}, () <int> => 1, () => 1] {
				try { check(f, 1, 2); n += true } catch { n += false }
			}
			return n`, nil, Array{True, False, True})
		})
	}
	// an interface whose method returns itself
	testExpectRun(t, `interface Node { next() <Node> }
	ok := {next: () <Node> => nil} :: Node
	bad := {next: () <int> => 1}
	try { bad :: Node; return false } catch { return true }`, nil, True)
}

// A type named by a header, or by a function's return, may be declared after it;
// interfaces may name each other.
func TestFuncTypeHoisted(t *testing.T) {
	testExpectRun(t, `T := <() <Table>>
	interface Table { a int }
	try { (() <str> => "") :: T; return 0 } catch {}
	return ({fn: () <Table> => ({a: 1})}.fn :: T)().a`, nil, Int(1))
	testExpectRun(t, `f := () <Table> => ({a: 1})
	interface Table { a int }
	return f().a`, nil, Int(1))
	const mutual = `interface A { b? B, name str }
	interface B { a() <A> }
	`
	testExpectRun(t, mutual+`
	x := {name: "x", b: {a: () <A> => nil}} :: A
	n := 0
	bad := [{name: "x", b: {a: () <int> => 1}}, {name: "x", b: 1}]
	for v in bad { try { v :: A } catch { n++ } }
	return n`, nil, Int(2))
	expectErrHas(t, `interface A { *B, x int }
	interface B { *A, y int }`, newOpts().CompilerError(), "initialization cycle")
}

// A type of a function made in Go: given to a script, and used by the host.
func TestNewFuncType(t *testing.T) {
	rows := NewFuncType("RowsFunc", NewFunctionHeader().
		WithParams(func(p func(string) *ParamBuilder) {
			p("offset").Type(TInt)
			p("limit").Type(TInt)
		}).
		WithReturnVars(func(ret func(string, ...TypeAssigner)) { ret("", TArray) }))
	table := (&Interface{IName: "Table"}).
		WithField("columns", TArray).
		WithNullableField("header", TArray).
		WithField("rows", rows)
	fn := NewFuncType("TableFunc", NewFunctionHeader().
		WithReturnVars(func(ret func(string, ...TypeAssigner)) { ret("", table) }))

	require.Equal(t, "<RowsFunc(offset int, limit int) <array>>", rows.String())
	require.Equal(t, "RowsFunc", TypeAssignerName(rows))

	opts := func() *VMTestOpts {
		return newOpts().Args(rows, table, fn)
	}
	const params = "param (RowsFunc, Table, TableFunc)\n"
	testExpectRun(t, params+`f := () <Table> => ({columns: [], rows: (o, l) => [o, l]})
	return ((f :: TableFunc)() :: Table).rows(1, 2)`, opts(), Array{Int(1), Int(2)})
	expectErrHas(t, params+`return (() <str> => "") :: TableFunc`, opts(),
		"is not assignable to ‹TableFunc›: it returns ‹str›, not ‹Table›")
	expectErrHas(t, params+`return ((x) => x) :: TableFunc`, opts(), "it takes 1 parameter, not 0")
	expectErrHas(t, params+`return ((a, b str) => []) :: RowsFunc`, opts(),
		"its 2nd parameter (limit) takes ‹str›, not ‹int›")
	expectErrHas(t, params+`return {columns: [], rows: [1]} :: Table`, opts(), "‹Table›")

	// with no VM: what needs none is told
	ok, err := rows.CanAssign(Int(1))
	require.NoError(t, err)
	require.False(t, ok)
}
