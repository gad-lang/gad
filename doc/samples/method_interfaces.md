
# Func Headers and Method Interfaces

Gad can describe function signatures as values and group them into **method
interfaces**, then check whether a callable satisfies one — a lightweight,
structural (duck-typed) contract for functions. (The richer `interface { … }`
construct — typed fields, accessors, methods — is in
[interfaces.gad](interfaces.gad).)

## Func-header values

A signature between angle brackets is a **func-header** value (`<()>`, `<(v int)>`,
`<(a int, b str) <r bool>>`). A bare positional entry is a **type**, not a name
(`(int)` is `(_ int)`); write `name type` for a named parameter. It evaluates to a
`FunctionHeader` whose `name`, `params`, `namedParams` and `return` are read by
indexing (each parameter is a `typedIdent`).

```gad
h := <(a int, b str) <r bool>>
info := [len(h.params), h.params[0].name, h.params[1].name, h.return[0].name]
info
= [2, "a", "b", "r"]
```

## A header is a type

A header is the type of the functions of its signature. Named, it goes where any
type does — a cast `fn :: Rows`, a field, a parameter, a return, `[]Rows` — or it
is written in place, `<(…) <…>>`. A function is of it when:

- it takes as many parameters;
- each takes the type the header gives (`(v int|str)` serves `<(v int)>`, not the
  other way round);
- it returns the type the header asks (`<int>` serves `<int?>`, not the other way
  round).

What is not declared, on either side, is not compared: a function written with no
types serves, and its values are checked when it is called. The error says what
does not match.

```gad
Rows := <(offset int, limit int) <array>>

// the function itself is given back
rows := (offset, limit) => [offset, limit]
(rows :: Rows)(10, 5)
= [10, 5]

// in a field, and in a parameter
interface Table { name str, rows Rows }
first := (source Rows) => source(0, 1)
table := {name: "t", rows: rows} :: Table
first(table.rows)
= [0, 1]

// refused, saying why
strings := import("strings")
why := func(fn) {
    try { fn :: Rows } catch err { return strings.split(err.message, "›: ")[1] }
    return "ok"
}
[why((a) => []), why((a int, b str) => []), why((a, b) <str> => ""), why(1), why(rows)]
= [
    "it takes 1 parameter, not 2",
    "its 2nd parameter (limit) takes ‹str›, not ‹int›",
    "it returns ‹str›, not ‹array›",
    "it is not a function",
    "ok",
]
```

## Method interfaces (`meti`)

`meti { … }` lists one or more required headers (without the angle brackets),
separated by commas or newlines, and evaluates to a `MethodInterface` exposing
`name` and `headers`. The statement form `meti Name { … }` binds a const.
Interfaces merge with `+` (two) or `++` (with a list).

## Checking conformance with `implements`

`implements(fn, mi, *otherMi)` reports whether `fn` provides **every** header of
all the given interfaces — or headers, `implements(fn, <(int)>)`. A header matches
one of `fn`'s methods by the rules above, so a multi-method function can satisfy
several interfaces at once.

```gad
Stringer := meti { () <str> }
HasAdd := meti { (a int) }
func shape() => "shape" // a function with several methods…
met shape(a int) => a * a
okStr := implements(func() => "x", Stringer) // true
badArity := implements(func(a) => a, Stringer) // false (arity)
both := implements(shape, Stringer, HasAdd)    // true — satisfies both
merged := implements(shape, Stringer + HasAdd) // true (`+` merges interfaces)
[okStr, badArity, both, merged]
= [true, false, true, true]
```

## Example — `method_interfaces.gad`

```gad
example header {
    h := <(a int, b str) <r bool>>
    info := [len(h.params), h.params[0].name, h.params[1].name, h.return[0].name]
    info
    = [2, "a", "b", "r"]
}

example type {
    Rows := <(offset int, limit int) <array>>

    // the function itself is given back
    rows := (offset, limit) => [offset, limit]
    (rows :: Rows)(10, 5)
    = [10, 5]

    // in a field, and in a parameter
    interface Table { name str, rows Rows }
    first := (source Rows) => source(0, 1)
    table := {name: "t", rows: rows} :: Table
    first(table.rows)
    = [0, 1]

    // refused, saying why
    strings := import("strings")
    why := func(fn) {
        try { fn :: Rows } catch err { return strings.split(err.message, "›: ")[1] }
        return "ok"
    }
    [why((a) => []), why((a int, b str) => []), why((a, b) <str> => ""), why(1), why(rows)]
    = [
        "it takes 1 parameter, not 2",
        "its 2nd parameter (limit) takes ‹str›, not ‹int›",
        "it returns ‹str›, not ‹array›",
        "it is not a function",
        "ok",
    ]
}

example implements {
    Stringer := meti { () <str> }
    HasAdd := meti { (a int) }
    func shape() => "shape" // a function with several methods…
    met shape(a int) => a * a
    okStr := implements(func() => "x", Stringer) // true
    badArity := implements(func(a) => a, Stringer) // false (arity)
    both := implements(shape, Stringer, HasAdd)    // true — satisfies both
    merged := implements(shape, Stringer + HasAdd) // true (`+` merges interfaces)
    [okStr, badArity, both, merged]
    = [true, false, true, true]
}

return implements(shape, Stringer, HasAdd)
```
