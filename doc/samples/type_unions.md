
# Type Unions and Behavioural Interfaces

A **type** in Gad is a first-class value usable wherever a type is expected: a
parameter type, a [return type](return_types.gad) `<T>`, and the `::` checked cast. Besides the
concrete types (`int`, `str`, …), Gad has **type unions** and **behavioural
interfaces**.

## Type unions

A union of types is written with `|` directly wherever a type is expected — a
parameter type (`func(v int|uint)`), a type-parameter constraint (`[T int|uint]`)
and a return type (`func() <int|str>`). To name a union or pass it around as a
value, write `type <T1|T2|…>`:

- **expression** — `const number = type <int|uint|float|decimal>`
- **statement**  — `type number <int|uint|float|decimal>` (sugar for the const)

A value satisfies the union when it matches any member, and unions **nest** — a
named union can appear inside another union (`str|number`). The builtin `number`
(`int|uint|float|decimal`) is one such union.

`type` stays an ordinary identifier everywhere else (`.type`, `type = …`,
`type := …`); it is only a type-union keyword when followed by `<`.

```gad
type number <int|uint|float|decimal> // named union (statement form)
addOne := func(v number) <number> => v + 1
// inline unions need no naming — here in both a parameter and a return type
pick := func(v int|str) <int|str> => v
// nested: a union can contain another named union
label := func(v str|number) => isStr(v) ? "text" : "num"
[addOne(2), addOne(2.5), pick(5), pick("x"), 1 :: number, label("hi"), label(3)]
= [3, 3.5, 5, "x", 1, "text", "num"]
```

## Spreading an array of types: `*arr`

The members of a union may come from a list known only at run time — the
classes the modules of a glob import export, those a plugin brings. In a
`type <…>` (and a `type NAME <…>`), a member `*X` whose value is an **array of
types** spreads them into the union, in their order, mixed with the members
written beside it:

- `type <*layouts>` — the union of the array's types;
- `type Choice <Default | *layouts | Other | *more>` — written members and
  arrays together;
- `*obj.list`, `*obj["list"]` — the array by a selector or an index;
- an array within the array is spread in turn, and an empty one adds nothing.

Everywhere else `*T` is a **pointer type**, and in a union it still is when X
is a type: `type <*int>` is the union of the pointer type `*int` (a pointer's
target is a type, never an array, so the two never meet). `*<A|B>` and `*[]T`
are always pointer types.

```gad
class Default {}
class PostList {}
class Index {}
// what a directory of modules gave: known only at run time
layouts := [PostList, [Index]]
type Layout <Default | *layouts>
accepts := func(v) { try { v :: Layout; return true } catch { return false } }
plugins := {extra: [str]}
[
    str(Layout),
    accepts(Index()),
    accepts(1),
    str(type <*plugins.extra | int>),
    str(type <*int>),                 // X a type: the pointer type
]
= ["Default|PostList|Index", true, false, "str|int", "*int"]
```

## Behavioural interfaces

The builtin interfaces match values by the behaviour they provide, not by a
named type — so they accept anything (built-in or user-defined) that behaves the
right way:

| Interface         | Matches a value that…                     |
|-------------------|-------------------------------------------|
| `iterable`        | can be iterated (array, dict, str, a class with `iterator`) |
| `callable`        | can be called                             |
| `lengther`        | has a length (`len`)                      |
| `indexable`       | supports `obj[i]`                         |
| `indexAssignable` | supports `obj[i] = v`                     |
| `indexDeletable`  | supports deleting an index                |
| `readable`        | can be read from (a reader/buffer)        |
| `writable`        | can be written to (a writer/buffer)       |
| `classType`       | is a class object (`Class(…)` / `class`)  |
| `classInstance`   | is an instance of a class                 |

```gad
sum := func(xs iterable) { total := 0; for v in xs { total += v }; return total }
apply := func(f callable, x) => f(x)
size := func(x lengther) => len(x)
first := func(x indexable) => x[0]
[sum([1, 2, 3]), apply(func(n) => n * 2, 21), size("abc"), first([7, 8, 9])]
= [6, 42, 3, 7]
```

## Classes: `classType` and `classInstance`

`Class("Name", …)` (or the `class` keyword) yields a **classType**; calling that
class yields a **classInstance**. The two interfaces let a signature require one
or the other.

```gad
class Point { // the statement form names the class (an expression `class { … }` is anonymous)
    x = 0
    y = 0
    methods { sum() => this.x + this.y }
}
// a classType is a class; calling it makes a classInstance
build := func(t classType) <classInstance> => t(; x = 3, y = 4)
p := build(Point)
[typeName(Point), typeName(p), p.sum()]
= ["Class", "Point", 7]
```

## Example — `type_unions.gad`

```gad
example unions {
    type number <int|uint|float|decimal> // named union (statement form)
    addOne := func(v number) <number> => v + 1
    // inline unions need no naming — here in both a parameter and a return type
    pick := func(v int|str) <int|str> => v
    // nested: a union can contain another named union
    label := func(v str|number) => isStr(v) ? "text" : "num"
    [addOne(2), addOne(2.5), pick(5), pick("x"), 1 :: number, label("hi"), label(3)]
    = [3, 3.5, 5, "x", 1, "text", "num"]
}

example unions_spread {
    class Default {}
    class PostList {}
    class Index {}
    // what a directory of modules gave: known only at run time
    layouts := [PostList, [Index]]
    type Layout <Default | *layouts>
    accepts := func(v) { try { v :: Layout; return true } catch { return false } }
    plugins := {extra: [str]}
    [
        str(Layout),
        accepts(Index()),
        accepts(1),
        str(type <*plugins.extra | int>),
        str(type <*int>),                 // X a type: the pointer type
    ]
    = ["Default|PostList|Index", true, false, "str|int", "*int"]
}

example interfaces {
    sum := func(xs iterable) { total := 0; for v in xs { total += v }; return total }
    apply := func(f callable, x) => f(x)
    size := func(x lengther) => len(x)
    first := func(x indexable) => x[0]
    [sum([1, 2, 3]), apply(func(n) => n * 2, 21), size("abc"), first([7, 8, 9])]
    = [6, 42, 3, 7]
}

example classes {
    class Point { // the statement form names the class (an expression `class { … }` is anonymous)
        x = 0
        y = 0
        methods { sum() => this.x + this.y }
    }
    // a classType is a class; calling it makes a classInstance
    build := func(t classType) <classInstance> => t(; x = 3, y = 4)
    p := build(Point)
    [typeName(Point), typeName(p), p.sum()]
    = ["Class", "Point", 7]
}

return "type unions"
```
