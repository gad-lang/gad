package gad_test

import (
	"testing"

	. "github.com/gad-lang/gad"
)

// A field's default is of its type as a value given to the constructor is: a
// dict built into its class, a name into a member of its enum; a default of
// another type refused — a literal, a computed one, a mixin's. A value set
// to a typed field after (`p.n = v`) too. A field with no default stays nil.
func TestClassDefaultsTyped(t *testing.T) {
	const decls = `enum Paper { a4; a5 }
		class M { top int = 1 }
		class P { paper Paper = "a5"; m M = {top: 3}; n? int; k int = (func() { return 2 })() }
		`
	testExpectRun(t, decls+`p := P(); return [typeName(p.paper), p.paper.name, typeName(p.m), p.m.top, p.n, p.k]`,
		nil, Array{Str("Paper"), Str("a5"), Str("M"), Int(3), Nil, Int(2)})
	// set after: built as given, or refused
	testExpectRun(t, decls+`p := P(); p.m = {top: 9}; p.paper = "a4"; return [typeName(p.m), p.m.top, p.paper.name]`,
		nil, Array{Str("M"), Int(9), Str("a4")})
	expectErrHas(t, decls+`p := P(); p.k = "x"; return p`, newOpts(), `field "k" expects int, got str`)
	expectErrHas(t, decls+`p := P(); p.k = nil; return p`, newOpts(), `field "k" expects int, got nil`)
	// defaults of another type: refused when an instance is made
	expectErrHas(t, `class S { n int = "x" }; return S()`, newOpts(), `the default of S.n`)
	expectErrHas(t, `class S { n int = (func() { return "c" })() }; return S()`, newOpts(), `the default of S.n`)
	expectErrHas(t, `mixin X { m int = "bad" }; class Q { use X }; return Q()`, newOpts(), `the default of Q.m`)
	// a field with no default: nil, not refused
	testExpectRun(t, `class S { n int }; return S().n`, nil, Nil)
}

// A whole number is a float or a decimal where one is written — a default, a
// value given, a set, a typed var —: no value lost; a float is not an int.
func TestTypedWholeNumbers(t *testing.T) {
	testExpectRun(t, `
		class M { top float = 20; d decimal = 3; u float = 2u }
		m := M(; top=25)
		m.u = 7
		var x float = 1
		return [m.top, typeName(m.d), m.u, x]`,
		nil, Array{Float(25), Str("decimal"), Float(7), Float(1)})
	expectErrHas(t, `class M { n int = 2.5 }; return M()`, newOpts(), `field "n" expects int, got float`)
}
