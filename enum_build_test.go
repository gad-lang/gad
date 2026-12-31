package gad_test

import (
	"testing"

	. "github.com/gad-lang/gad"
)

const enumsAB = "enum A { a; [label=\"b\"] b }; enum B { x = 10; y }\n"

func pairs(kv ...any) (out KeyValueArray) {
	for i := 0; i < len(kv); i += 2 {
		out = append(out, &KeyValue{K: Str(kv[i].(string)), V: kv[i+1].(Object)})
	}
	return
}

// `*Parent` gives the members of another enum — or of several, anywhere — with
// their values and metadata; the field after goes on from the last of them.
func TestEnumParent(t *testing.T) {
	run := func(src string, want Object) { t.Helper(); testExpectRun(t, src, nil, want) }

	run(enumsAB+`enum C { *A; c; *B; d }; return C.@pairs`,
		pairs("a", Uint(1), "b", Uint(2), "c", Uint(3), "x", Int(10), "y", Int(11), "d", Int(12)))
	run(enumsAB+`enum C { *[A, B]; d }; return [C.@names, C.@parents[0] == A, C.@parents[1] == B, len(A.@parents)]`,
		Array{Array{Str("a"), Str("b"), Str("x"), Str("y"), Str("d")}, True, True, Int(0)})

	// a member is of the child: its value the same, its metadata too
	run(enumsAB+`enum C { *A }
		return [C.a == A.a, C.a.@value == A.a.@value, C.a.@enum == C, C.b.@meta == A.b.@meta, C.b.@index]`,
		Array{False, True, True, True, Int(1)})

	// from the last, not from the greatest; the sign, the bits and a `_` go on
	run(`enum P { a = 10; b = 2 }; enum C { *P; c }; return C.@values`, Array{Int(10), Int(2), Int(3)})
	run(`enum P { -a; b }; enum C { *P; c; +d }; return C.@values`, Array{Int(-1), Int(-2), Int(-3), Int(4)})
	run(`enum P { bit a; b }; enum C { *P; c; all = a | c }; return C.@values`,
		Array{Uint(1), Uint(2), Uint(4), Uint(5)})
	run(`enum P { a = 4u }; enum C { bit x; *P; y }; return C.@values`, Array{Uint(1), Uint(4), Uint(8)})
	run(`enum P { a; _ }; enum C { *P; c }; return C.@values`, Array{Uint(1), Uint(3)})
	run(`enum P { }; enum C { a; *P; b }; return C.@values`, Array{Uint(1), Uint(2)})

	// declared after, of a function's, written there, a builtin one
	run(`enum C { *P; c }; enum P { a }; return C.@values`, Array{Uint(1), Uint(2)})
	run(`enum P { a }; f := func() { enum C { *P; c }; return C }; return [f().c.@value, f() == f()]`, Array{Uint(2), True})
	run(`enum C { *(enum { a; b }); c }; return C.@values`, Array{Uint(1), Uint(2), Uint(3)})
	run(`enum C { *gad.SortOrder; c }; return C.@names`, Array{Str("asc"), Str("desc"), Str("c")})

	// the same member by two parents is one
	run(`enum A { a; b }; enum B { *A; c }; enum C { *A; d = 9 }; enum D { *B; *C; e }; return D.@pairs`,
		pairs("a", Uint(1), "b", Uint(2), "c", Uint(3), "d", Int(9), "e", Int(10)))

	// known only where it is declared: a parameter, an array of them
	run(enumsAB+`f := func(p) { enum C { *p; c }; return C }
		return [f(A).c.@value, f([A, B]).c.@value, f(A).@parents[0] == A, f(A) == f(A)]`,
		Array{Uint(3), Int(12), True, False})
}

// An array of parents that has itself is an error, not a stack that never ends;
// enums written in one another, each compiled once; a parent twice is one.
func TestEnumParentsBounded(t *testing.T) {
	expectErrHas(t, `a := [nil]; a[0] = a; enum C { *a }; return C`, nil, `more than 10000 parents`)
	expectErrHas(t, `a := [nil, nil]; a[0] = a; a[1] = a; enum C { *a }; return C`, nil, `more than 10000 parents`)
	src := `enum { x }`
	for range 40 {
		src = `enum { *(` + src + `) }`
	}
	testExpectRun(t, `enum C { *(`+src+`); y }; return C.@values`, nil, Array{Uint(1), Uint(2)})
	testExpectRun(t, `enum A { a }; enum C { *A; b; *A; *[A, A]; c = 5 }; return [C.@names, len(C.@parents)]`,
		nil, Array{Array{Str("a"), Str("b"), Str("c")}, Int(1)})
}

// `**Expr` gives members: a dict by their values, a key-value array in its
// order, each a value, a spec with metadata, or — in an array — the next one.
func TestEnumGivenMembers(t *testing.T) {
	run := func(src string, want Object) { t.Helper(); testExpectRun(t, src, nil, want) }

	// a constant and one of a call are read alike
	for _, body := range []string{
		`enum C { a; **{k: 21u, j: 20}; d; **(; m=40, n, o={meta: {label: "O"}}); e }`,
		`f := (x) => x; enum C { a; **f({k: 21u, j: 20}); d; **f((; m=40, n, o={meta: {label: "O"}})); e }`,
	} {
		run(body+`; return [C.@pairs, C.o.@meta]`, Array{
			pairs("a", Uint(1), "j", Int(20), "k", Uint(21), "d", Uint(22), "m", Int(40), "n", Int(41), "o", Int(42), "e", Int(43)),
			pairs("label", Str("O"))})
	}
	// equal order whatever the dict's own is
	for range 20 {
		run(`enum C { **{z: 1, y: 2, x: 3, w: 4, v: 5}; u }; return C.@names`,
			Array{Str("z"), Str("y"), Str("x"), Str("w"), Str("v"), Str("u")})
	}
	// metadata: a dict by its keys, an array in its order; the spec either
	run(`enum C { **{a: {value: 1, meta: {z: 1, b: 2}}, c: (; value=2, meta=(; z=1, b=2))} }
		return [C.a.@meta, C.c.@meta]`, Array{pairs("b", Int(2), "z", Int(1)), pairs("z", Int(1), "b", Int(2))})
	run(`enum C { **{a: -5, b: {value: 2}}; c }; return C.@pairs`, pairs("a", Int(-5), "b", Int(2), "c", Int(3)))

	// several; nil gives none; the pairs of another enum
	run(enumsAB+`enum C { **nil; **A.@pairs; **{c: 3}; d; e = a | d }; return [C.@values, len(C.@parents)]`,
		Array{Array{Uint(1), Uint(2), Int(3), Int(4), Int(5)}, Int(0)})
	// under `bit`, the next bit past the ones given
	run(`enum C { bit a; **{b: 8}; c }; return C.@values`, Array{Uint(1), Int(8), Int(16)})

	// the functions it calls, and their consts, declared after
	run(`enum C { **load() }; const load = () => ({a: base}); const base = 7; return C.a.@value`, Int(7))

	// a type as any other
	run(`enum C { **((x) => x)({a: 1}) }; f := func(c C) => c.@name; return [f(C.a), ("a" :> C) == C.a, (1 :> C) == C.a]`,
		Array{Str("a"), True, True})
}

// A name twice is an error; a value too when an inherited or a given member
// has it, unless a field writes it.
func TestEnumConflicts(t *testing.T) {
	bad := func(src, msg string) {
		t.Helper()
		// at compile time, and where it is declared
		expectErrHas(t, src, newOpts().CompilerError(), msg)
		expectErrHas(t, src[:len(src)-1]+"; **((x) => x)(nil) }", nil, msg)
	}
	bad(`enum E { a; b; a }`, `enum E: duplicated member "a"`)
	bad(enumsAB+`enum C { *A; a }`, `enum C: "a" is already a member (*A)`)
	bad(enumsAB+`enum C { a; *A }`, `enum C: "a" (*A) is already a member`)
	bad(enumsAB+`enum C { *A; **{b: 9} }`, `enum C: "b" (**{ b: 9 }) is already a member (*A)`)
	bad(`enum A { a }; enum B { b }; enum C { *A; *B }`, `enum C: value 1 of "b" (*B) is already "a" (*A)`)
	bad(`enum A { a }; enum B { b }; enum C { *[A, B] }`, `enum C: value 1 of "b" (*B) is already "a" (*A)`)
	bad(`enum A { a }; enum C { x; *A }`, `enum C: value 1 of "a" (*A) is already "x"`)
	bad(`enum A { a = 5; b = 4 }; enum C { *A; c }`, `enum C: value 5 of "c" is already "a" (*A)`)
	bad(`enum C { **{a: 1, b: 1u} }`, `value 1 of "b" (**{a: 1, b: 1u}) is already "a"`)

	// written, or as it is in the body or in the parent
	testExpectRun(t, `enum A { a; b = 1; c = 1 }; enum C { *A; d = a; e = 1u }; return [C.@values, (1 :> C) == C.a]`,
		nil, Array{Array{Uint(1), Int(1), Int(1), Uint(1), Uint(1)}, True})
	testExpectRun(t, `enum A { a }; enum C { z = 1; *A }; return C.@names`, nil, Array{Str("z"), Str("a")})
}

// What an item may not be, said with its name.
func TestEnumItemErrors(t *testing.T) {
	for _, c := range [][2]string{
		{`**f({a: 1.5})`, `the value of "a" is an int or a uint, not float`},
		{`**f({a: nil})`, `the value of "a" is an int or a uint, not nil`},
		{`**f({a: yes})`, `the value of "a" is an int or a uint, not flag`},
		{`**f({a: {meta: {x: 1}}})`, `"a" has no value: the members of a dict have no order`},
		{`**f({a: {value: 1, met: 1}})`, `no "met" in the spec of "a" (value, meta)`},
		{`**f({a: {value: 1, meta: 3}})`, `the meta of "a" is a dict or a key-value array, not int`},
		{`**f({"a b": 1})`, `a b is not the name of a member`},
		{`**f({"@x": 1})`, `@x is not the name of a member`},
		{`**f({_: 1})`, `_ is not the name of a member`},
		{`**f([1])`, `a dict or a key-value array of members, not array`},
		{`**P`, `an enum is spread with ` + "`*`, not `**`"},
		{`*f(3)`, `an enum or an array of enums, not int`},
		{`*f([P, 3])`, `an enum or an array of enums, not int`},
		{`**f({a: 1}); b = a | zz`, `enum value references unknown field "zz"`},
	} {
		expectErrHas(t, `f := (x) => x; enum P { p = 90 }; enum C { `+c[0]+` }`, nil, c[1])
	}
	// one written as a type is a constant
	expectErrHas(t, `f := (x) => x; interface I { m enum { **f({a: 1}) } }`, newOpts().CompilerError(), `need an enum declared`)
	testExpectRun(t, `enum P { a }; interface I { m enum { *P; **{b: 5} } }; return [({m: "b"} :> I).m.@value]`, nil, Array{Int(5)})
}

// The `**Expr` of a class and of an interface give metadata as an enum's does:
// a dict or a key-value array, for a field, a method and a property.
func TestSpreadMemberMeta(t *testing.T) {
	label := pairs("label", Str("L"))
	testExpectRun(t, `class C { **{
			fields: {f: (; default=1, meta={label: "L"})},
			methods: {m: {handlers: (this) => 2, meta: {label: "L"}}, k: (; handlers=[(this) => 3], meta=(; label="L"))},
			props: {p: {get: (this) => this.f, set: [(this, v int) => { this.f = v }], meta: {label: "L"}}, q: func { (this) => 4 }},
		} }
		c := C(); c.p = 7
		return [C.@fields.f.@meta, C.@methods.m.@meta, C.@methods.k.@meta, C.@props.p.@meta, c.m(), c.k(), c.p, c.q]`,
		nil, Array{label, label, label, label, Int(2), Int(3), Int(7), Int(4)})
	// a dict is the default of a class's field, as it was
	testExpectRun(t, `class C { **{fields: {f: {meta: 1}}} }; return C().f`, nil, Dict{"meta": Int(1)})
	for _, c := range [][2]string{
		{`{fields: {f: (; meta=3)}}`, `field "f": meta is a dict or a key-value array, not int`},
		{`{methods: {m: {handlers: (this) => 1, meta: 3}}}`, `method "m": meta is a dict or a key-value array, not int`},
		{`{props: {p: {meta: {a: 1}}}}`, `prop "p": no get and no set in its spec`},
		{`{props: {p: {got: 1}}}`, `prop "p": no "got" in its spec (get, set, meta)`},
		{`{props: {p: {get: (this, v) => 1}}}`, `prop "p": get takes 1 parameter(s), not 2`},
		{`{props: {p: {get: 1}}}`, `prop "p": get is a function, not int`},
	} {
		expectErrHas(t, `class C { **`+c[0]+` }`, nil, c[1])
	}

	testExpectRun(t, `r := (o) => 1; interface I { **{
			fields: {f: {types: [int], meta: {label: "L"}}, g: (; types=[int], meta={label: "L"})},
			methods: {m: {headers: <() <int>>, meta: {label: "L"}}},
			props: {p: {get: <() <int>>, meta: {label: "L"}}},
			funcs: {r: {fn: r, headers: [<(@self)>]}},
		} }
		return [I.fields[0].@meta, I.fields[1].@meta, I.methods[0].@meta, I.props[0].@meta, len(I.methods[0].headers)]`,
		nil, Array{label, label, label, label, Int(1)})
	for _, c := range [][2]string{
		{`{fields: {f: {types: [int], meta: 3}}}`, `field f: meta is a dict or a key-value array, not int`},
		{`{methods: {m: {meta: {a: 1}}}}`, `method m: no headers in its spec`},
		{`{methods: {m: {header: 1}}}`, `method m: no "header" in its spec (headers, meta)`},
		{`{props: {p: (; meta=3)}}`, `prop p: meta is a dict or a key-value array, not int`},
	} {
		expectErrHas(t, `interface I { **`+c[0]+` }`, nil, c[1])
	}
}

// BenchmarkEnumBuilt builds an enum where it is declared; one of parents known
// at compile time is a constant, and costs what any other does.
func BenchmarkEnumBuilt(b *testing.B) {
	for _, bc := range []struct{ name, src string }{
		{"constant", `enum A { a; b }; f := func() { enum C { *A; c; **{d: 9} }; return C }; for i in 1..1000 { f() }`},
		{"built", `enum A { a; b }; g := {d: 9}; f := func() { enum C { *A; c; **g }; return C }; for i in 1..1000 { f() }`},
	} {
		b.Run(bc.name, func(b *testing.B) {
			bs := NewBuiltins()
			res, err := Compile(NewSymbolTable(bs.NameSet), []byte(bc.src), CompileOptions{})
			if err != nil {
				b.Fatal(err)
			}
			bi := bs.Build()
			b.ResetTimer()
			for b.Loop() {
				if _, err := NewVM(bi, res.Bytecode).Run(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
