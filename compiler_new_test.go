package gad_test

import (
	"testing"

	. "github.com/gad-lang/gad"
)

// new(…) is contextual: where a type is written beside it — a field's
// default, a param's, a named param's, a typed var's or const's — a value of
// that type made by its arguments (`x T = new(a)` is `x T = T(a)`); in the
// arguments of another, made of the type of the field it is given to; `new`
// elsewhere a name as any.
func TestContextualNew(t *testing.T) {
	const decls = `
		enum Paper { a4; a5 }
		class Margins { top float = 20.0; inner float = 20.0 }
		class Page { paper Paper = #a5; margins Margins = new(; top=10.0) }
		`
	testExpectRun(t, decls+`
		class Book { page Page = new(; paper=#a4, margins=new(; inner=30.0)) }
		b := Book()
		return [b.page.paper.name, b.page.margins.top, b.page.margins.inner]`,
		nil, Array{Str("a4"), Float(20), Float(30)})
	// a param's default, a named param's, a typed var's, a const's
	testExpectRun(t, decls+`
		param (; p Page = new(; paper=#a4))
		f := func(; m Margins = new(; top=1.0)) => m.top
		var x Page = new()
		const k Margins = new(; inner=2.0)
		return [p.paper.name, f(), typeName(x), k.inner]`,
		nil, Array{Str("a4"), Float(1), Str("Page"), Float(2)})
	// nullable: the type, not nil; a generic's instance
	testExpectRun(t, decls+`
		class Box[T] { item? T = new() }
		var m? Margins = new(; top=5.0)
		return [m.top, typeName(Box[Margins]().item)]`,
		nil, Array{Float(5), Str("Margins")})
	// elsewhere, new is a name as any
	testExpectRun(t, `new := func(x) => x * 2; return new(21)`, nil, Int(42))
	// no type, or one of several: an error where it is written
	expectCompileError(t, `class C { x = new() }`, `new(…): x has no type to make`)
	expectCompileError(t, `class A {}; class B {}; class C { x A|B = new() }`, `the type of x is one of several (A|B)`)
	// nested, given to a field of several types
	expectErrHas(t, `class A {}; class B {}; class C { x A|B }; class D { c C = new(; x=new()) }; return D()`,
		newOpts(), `its type is one of several`)
}

// A var or a const declared with a type takes values of it — as a typed
// field does: built into it (a dict into a class, a name into an enum) —
// when declared and when set after (`=`, `+=`, `++`, in a closure too); a
// value of another type is a TypeError naming it.
func TestTypedVarConst(t *testing.T) {
	testExpectRun(t, `
		enum Paper { a4; a5 }
		class P { n int = 1 }
		var p P = {n: 3}
		const k Paper = "a5"
		var n int = 1
		n += 2
		n++
		set := func() { n = 10 }
		set()
		var s? str
		return [typeName(p), p.n, typeName(k), n, s]`,
		nil, Array{Str("P"), Int(3), Str("Paper"), Int(10), Nil})
	expectErrHas(t, `var n int = "x"; return n`, newOpts(), `"n" expects int, got str`)
	expectErrHas(t, `var n int = 1; n = "x"; return n`, newOpts(), `"n" expects int, got str`)
	expectErrHas(t, `var n int = 1; f := func() { n = "x" }; f(); return n`, newOpts(), `"n" expects int, got str`)
	expectErrHas(t, `var n int = 1; n = nil; return n`, newOpts(), `"n" expects int, got nil`)
	expectErrHas(t, `const k int = "x"; return k`, newOpts(), `"k" expects int, got str`)
	// a var of the same name declared again (:=) is a var of its own, untyped
	testExpectRun(t, `var n int = 1; f := func() { n := "x"; return n }; return [f(), n]`, nil, Array{Str("x"), Int(1)})
}

// [override]: a field a class declares again over its parent's (`*P`) that
// the parent sees — its methods read it —, when made and when set after;
// without it, the parent keeps its own.
func TestClassFieldOverride(t *testing.T) {
	const decls = `
		class P { size str = "a5"; methods { css() => "size: " + this.size } }
		class Plain { *P; size str = "a4" }
		class Over { *P; [override] size str = "a4" }
		`
	testExpectRun(t, decls+`
		o := Over()
		before := o.css()
		o.size = "letter"
		return [Plain().css(), before, o.css(), Over(; size="b5").css()]`,
		nil, Array{Str("size: a5"), Str("size: a4"), Str("size: letter"), Str("size: b5")})
	// the parent takes it by its own type
	expectErrHas(t, `class P { n int = 1 }; class C { *P; [override] n int|str = "x" }; return C()`,
		newOpts(), `[override] C.n over P`)
}
