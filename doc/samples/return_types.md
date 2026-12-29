
# Return types

What a function returns is declared after its parameters, `func(…) <T>` — in
every form of a function: `(a) <T> => …`, `func f(a) <T> { … }`,
`export f(a) <T> => …`, a method, a property. It is the `::` cast built in the
header: each value returned is checked by the type, as a parameter is when the
function is called.

| Form | What the function returns |
|---|---|
| `<Table>` | the value itself |
| `<Table?>` | the value or `nil` |
| `<tb? Table>` | the same, named — not an array of one item |
| `<int\|str?>` | an `int`, a `str` or `nil`: the `?` is the whole union's |
| `<Table?, Point>` | exactly two values (`return a, b`), each checked |
| `<tb? Table, p Point>` | the same, named |

## One value

An interface is checked by value, so a dict of the right fields is a `Table`; one
missing a field is refused, as `{…} :: Table` is.

```gad
interface Table { columns array, total int }

states := () <Table> => ({columns: ["name"], total: 27})
broken := () <Table> => ({columns: ["name"]})   // no total

refused := ""
try { broken() } catch { refused = "refused" }
[states().total, refused]
= [27, "refused"]
```

## Nullable: `?`

A `?` accepts `nil` too. It goes **after the name** when there is one (`tb?
Table`, as in a field) and **after the type** when there is none (`Table?`).

A bare `return`, and the end of the body reached, return `nil`: an error in a
function whose type is not nullable.

```gad
find := func(xs array, x int) <int?> {
    for i, v in xs { if v == x { return i } }
    // the end reached: nil
}
label := (v) <int|str?> => v
size := func(ok) <int> { if ok { return 1 } }

refused := ""
try { size(false) } catch { refused = "refused" }
[find([5, 7], 7), find([5, 7], 9), label("a"), label(nil), refused]
= [1, nil, "a", nil, "refused"]
```

## Several values

`return a, b` returns an array; a list of types says how many values it has and
the type of each. The names document the values and are told by the errors — they
declare no variable. Either all the values are named or none is: a lone item is a
**type** in a return list (`<int, str>`), a **name** in a parameter list.

```gad
interface Table { total int }
class Point { x int }

load := func(id int) <tb? Table, p Point> {
    if id == 0 { return nil, Point(; x=0) }
    return {total: id}, Point(; x=id)
}
tb, p := load(3)
none, _ := load(0)

wrong := func() <tb? Table, p Point> { return nil, 1 }
message := ""
try { wrong() } catch err { message = err.message }
[tb.total, p.x, none, message]
= [3, 3, nil, "return of a function: 2nd (p): ‹int› is not assignable to ‹Point›"]
```

## When it is checked

- After the deferred handlers, which may change `$ret`.
- Inside the function: its own `try` catches the error, as it does the one of
  `return x :: T`.
- `<any>` checks nothing, and a function declaring no type pays nothing. A
  function calling itself last (a tail call) still takes one frame.
- The type is the one seen where the function is written: a parameter of the
  same name does not hide it (`func(str) <str> => str`).

A host whose code is known to be correct skips the check, for performance, by
`RunOpts{Flags: gad.RunFlagSkipReturnTypeCheck}`.

```gad
deferred := func() <int> {
    defer { $ret = 2 }   // checked after it
    return "x"
}
own := func() <int> {
    try { return "x" } catch { return 3 }
}
shadow := func(str) <str> => str
[deferred(), own(), shadow("a"), own.@ret]
= [2, 3, "a", "<int>"]
```

## Nullable parameters

A parameter is nullable the same way, `x? T`: `nil` or a `T`. It must still be
given (a positional one); among typed overloads, `nil` goes to the one taking it.

```gad
greet := func(name? str; greeting? str = "Hello") => [greeting, name]
kind := func kind {
    (v? int) => "int or nil"
    (v str)  => "str"
}
[greet(nil), greet("Ana"; greeting=nil), kind(nil), kind(1), kind("a")]
= [["Hello", nil], [nil, "Ana"], "int or nil", "int or nil", "str"]
```

## Every form of a function

The type is written the same way in a closure, a named function, one expression
or a block, and the methods of a class; `[T …]` before the parameters may be what
is returned.

```gad
closure := (v) <int> => v
block := func(v) <int> { return v }
func named(v) <int> => v
first := func[T int|str](xs array) <T?> { for v in xs { return v } }
class Box {
    value
    methods { int() <int> => this.value }
}

refused := 0
for f in [closure, block, named, (v) => Box(; value=v).int()] {
    try { f("x") } catch { refused += 1 }
}
[closure(1), block(2), named(3), Box(; value=4).int(), refused]
= [1, 2, 3, 4, 4]

[first(["a"]), first([]), first.@ret]
= ["a", nil, "<T?>"]
```

## A table read by pages

A function returning an interface whose field is a function: the caller gets a
`Table` checked, and asks it for the rows it needs.

The type of a function is its [header](method_interfaces.gad), `<(…) <…>>`: in a
field (`rows`), or named and used as any type (`TableFunc`, a function returning a
`Table`). It checks that the value is a function, how many parameters it takes,
their types and what it returns — of those declared: one written without types
serves; `callable` checks the first alone. What a call returns is checked by the
function's own `<T>`.

```gad
interface Table {
    columns array
    header? array
    total int
    rows <(offset int, limit int) <array>>
}

TableFunc := <() <Table>>

data := [["SP", 46], ["MG", 21], ["RJ", 17]]
states := () <Table> => ({
    columns: ["state", "population"],
    total: len(data),
    rows: (offset, limit) => data[offset:offset+limit],
})

// the page n of a table: takes the function, not the table
page := func(source TableFunc, n int, size int) <array> {
    table := source()
    offset := n * size
    left := table.total - offset
    return table.rows(offset, left < size ? left : size)
}
page(states, 0, 2)
= [["SP", 46], ["MG", 21]]
page(states, 1, 2)
= [["RJ", 17]]

(states :: TableFunc)().total
= 3

// refused: no function, one of other parameters, one of another return
refused := 0
for rows in [data, () => data] {
    try { t := {columns: [], total: 3, rows: rows} :: Table } catch { refused++ }
}
for source in [(id int) => id, () <str> => "a table"] {
    try { source :: TableFunc } catch { refused++ }
}
refused
= 4
```

See also [functions](functions.gad), [type unions](type_unions.gad),
[type parameters](type_parameters.gad) and [interfaces](interfaces.gad).

## Example — `return_types.gad`

```gad
example one {
    interface Table { columns array, total int }

    states := () <Table> => ({columns: ["name"], total: 27})
    broken := () <Table> => ({columns: ["name"]})   // no total

    refused := ""
    try { broken() } catch { refused = "refused" }
    [states().total, refused]
    = [27, "refused"]
}

example nullable {
    find := func(xs array, x int) <int?> {
        for i, v in xs { if v == x { return i } }
        // the end reached: nil
    }
    label := (v) <int|str?> => v
    size := func(ok) <int> { if ok { return 1 } }

    refused := ""
    try { size(false) } catch { refused = "refused" }
    [find([5, 7], 7), find([5, 7], 9), label("a"), label(nil), refused]
    = [1, nil, "a", nil, "refused"]
}

example several {
    interface Table { total int }
    class Point { x int }

    load := func(id int) <tb? Table, p Point> {
        if id == 0 { return nil, Point(; x=0) }
        return {total: id}, Point(; x=id)
    }
    tb, p := load(3)
    none, _ := load(0)

    wrong := func() <tb? Table, p Point> { return nil, 1 }
    message := ""
    try { wrong() } catch err { message = err.message }
    [tb.total, p.x, none, message]
    = [3, 3, nil, "return of a function: 2nd (p): ‹int› is not assignable to ‹Point›"]
}

example checked {
    deferred := func() <int> {
        defer { $ret = 2 }   // checked after it
        return "x"
    }
    own := func() <int> {
        try { return "x" } catch { return 3 }
    }
    shadow := func(str) <str> => str
    [deferred(), own(), shadow("a"), own.@ret]
    = [2, 3, "a", "<int>"]
}

example params {
    greet := func(name? str; greeting? str = "Hello") => [greeting, name]
    kind := func kind {
        (v? int) => "int or nil"
        (v str)  => "str"
    }
    [greet(nil), greet("Ana"; greeting=nil), kind(nil), kind(1), kind("a")]
    = [["Hello", nil], [nil, "Ana"], "int or nil", "int or nil", "str"]
}

example forms {
    closure := (v) <int> => v
    block := func(v) <int> { return v }
    func named(v) <int> => v
    first := func[T int|str](xs array) <T?> { for v in xs { return v } }
    class Box {
        value
        methods { int() <int> => this.value }
    }

    refused := 0
    for f in [closure, block, named, (v) => Box(; value=v).int()] {
        try { f("x") } catch { refused += 1 }
    }
    [closure(1), block(2), named(3), Box(; value=4).int(), refused]
    = [1, 2, 3, 4, 4]

    [first(["a"]), first([]), first.@ret]
    = ["a", nil, "<T?>"]
}

example pages {
    interface Table {
        columns array
        header? array
        total int
        rows <(offset int, limit int) <array>>
    }

    TableFunc := <() <Table>>

    data := [["SP", 46], ["MG", 21], ["RJ", 17]]
    states := () <Table> => ({
        columns: ["state", "population"],
        total: len(data),
        rows: (offset, limit) => data[offset:offset+limit],
    })

    // the page n of a table: takes the function, not the table
    page := func(source TableFunc, n int, size int) <array> {
        table := source()
        offset := n * size
        left := table.total - offset
        return table.rows(offset, left < size ? left : size)
    }
    page(states, 0, 2)
    = [["SP", 46], ["MG", 21]]
    page(states, 1, 2)
    = [["RJ", 17]]

    (states :: TableFunc)().total
    = 3

    // refused: no function, one of other parameters, one of another return
    refused := 0
    for rows in [data, () => data] {
        try { t := {columns: [], total: 3, rows: rows} :: Table } catch { refused++ }
    }
    for source in [(id int) => id, () <str> => "a table"] {
        try { source :: TableFunc } catch { refused++ }
    }
    refused
    = 4
}

return "ok"
```
