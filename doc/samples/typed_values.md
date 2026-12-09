
# Typed values: defaults, `new(…)`, typed `var` and `const`, `[override]`

A value given to a place written with a type — a field of a class, an
interface or a mixin, a `param`, a named param of a function, a `var` or a
`const` — is **of that type**: a value of it as it is, else **built into it**
as a value given to a constructor is — a dict into a class, a name into a
member of an enum (`"a4"`, `#a4`), an array into an array of classes, a whole
number into a `float` or a `decimal` (`top float = 20`) —, else refused with a
TypeError naming the place.

- **A field's default** is made of its type each time an instance is: a
  literal, a computed one (`= f()`), a mixin's. `n int = "x"` is an error when
  the class is instantiated, not a field holding a `str`.
- **A typed field set after** (`p.n = v`) is built or refused the same way.
- **`var x T = v`, `const k T = v`** — the name and its type as a `param`'s
  (`x? T` nullable, `x T|U` a union) —: the value given when declared, and
  each one set after (`x = v`, `x += v`, `x++`, in a closure too), of `T`.
  A `var` of the same name declared again with `:=` is a var of its own.

## Defaults and values of the type

```gad
enum Paper { a4; a5 }
class Margins { top float = 20 } // a whole number: a float
class Page {
    paper Paper = "a5"          // a name: a member of the enum
    margins Margins = {top: 9.0} // a dict: an instance of the class
    n? int
}
p := Page()
before := p.margins.top
p.margins = {top: 1}            // set after: built as given
refused := "set"
try { p.n = "x" } catch { refused = "refused" }
[typeName(p.paper), typeName(p.margins), before, p.margins.top, refused]
= ["Paper", "Margins", 9.0, 1.0, "refused"]
```

## `new(…)`: a value of the type of its place

Where a type is written beside it, **`new(args)`** is a value of that type
made by its arguments: `x T = new(a; k=v)` is `x T = T(a; k=v)` — no need to
write `T` twice, `page.PageSetup` of another module or `Box[int]` included. In
the arguments of another `new(…)` it is made of the type of the field it is
given to (known when it is given): `new(; margins=new(; top=1.0))`.

- It is **contextual**: only in those places (a field's default, a `param`'s,
  a named param's, a typed `var`'s or `const`'s, the arguments of a `new`).
  Elsewhere `new` is a name as any — `new := func(x) => x * 2` is fine.
- The place has **one type to make**: none (`x = new()`) or several
  (`x A|B = new()`) is a compile error; nullable (`x? T`) makes `T`.

```gad
enum Paper { a4; a5 }
class Margins { top float = 20.0; inner float = 20.0 }
class Page { paper Paper = #a5; margins Margins = new(; top=10.0) }
class Book {
    // new(…) of Page; inside it, new(…) of the field margins: Margins
    page Page = new(; paper=#a4, margins=new(; inner=30.0))
}
f := func(; m Margins = new(; top=1.0)) => m.top
var x Page = new()
new := func(v) => v * 2         // elsewhere: a name as any
b := Book()
[b.page.paper.name, b.page.margins.inner, f(), typeName(x), new(21)]
= ["a4", 30.0, 1.0, "Page", 42]
```

## Typed `var` and `const`

```gad
enum Paper { a4; a5 }
class P { n int = 1 }
var p P = {n: 3}                // built into P
const k Paper = "a5"            // a member of Paper
var n int = 1
n += 2
n++
var s? str                      // nullable: nil
refused := "set"
try { n = "x" } catch { refused = "refused" }
[typeName(p), typeName(k), n, s, refused]
= ["P", "Paper", 4, nil, "refused"]
```

## `[override]`: a field the parent sees

A class extending another (`*P`) holds its parent's fields in an instance of
the parent (as Go embeds a struct): a field it declares again is its own, and
a method of the parent still reads the parent's. **`[override]`** on the field
declared again makes the parent see it — set on the parent's instance when the
class's is made and each time it is set, by the parent's type.

```gad
class P {
    size str = "a5"
    methods { css() => "size: " + this.size }
}
class Plain { *P; size str = "a4" }             // P keeps its own
class Over { *P; [override] size str = "a4" }   // P sees it
o := Over()
o.size = "letter"
[Plain().css(), Over().css(), o.css()]
= ["size: a5", "size: a4", "size: letter"]
```

## Example — `typed_values.gad`

```gad
example defaults {
    enum Paper { a4; a5 }
    class Margins { top float = 20 } // a whole number: a float
    class Page {
        paper Paper = "a5"          // a name: a member of the enum
        margins Margins = {top: 9.0} // a dict: an instance of the class
        n? int
    }
    p := Page()
    before := p.margins.top
    p.margins = {top: 1}            // set after: built as given
    refused := "set"
    try { p.n = "x" } catch { refused = "refused" }
    [typeName(p.paper), typeName(p.margins), before, p.margins.top, refused]
    = ["Paper", "Margins", 9.0, 1.0, "refused"]
}

example contextualNew {
    enum Paper { a4; a5 }
    class Margins { top float = 20.0; inner float = 20.0 }
    class Page { paper Paper = #a5; margins Margins = new(; top=10.0) }
    class Book {
        // new(…) of Page; inside it, new(…) of the field margins: Margins
        page Page = new(; paper=#a4, margins=new(; inner=30.0))
    }
    f := func(; m Margins = new(; top=1.0)) => m.top
    var x Page = new()
    new := func(v) => v * 2         // elsewhere: a name as any
    b := Book()
    [b.page.paper.name, b.page.margins.inner, f(), typeName(x), new(21)]
    = ["a4", 30.0, 1.0, "Page", 42]
}

example typedVar {
    enum Paper { a4; a5 }
    class P { n int = 1 }
    var p P = {n: 3}                // built into P
    const k Paper = "a5"            // a member of Paper
    var n int = 1
    n += 2
    n++
    var s? str                      // nullable: nil
    refused := "set"
    try { n = "x" } catch { refused = "refused" }
    [typeName(p), typeName(k), n, s, refused]
    = ["P", "Paper", 4, nil, "refused"]
}

example override {
    class P {
        size str = "a5"
        methods { css() => "size: " + this.size }
    }
    class Plain { *P; size str = "a4" }             // P keeps its own
    class Over { *P; [override] size str = "a4" }   // P sees it
    o := Over()
    o.size = "letter"
    [Plain().css(), Over().css(), o.css()]
    = ["size: a5", "size: a4", "size: letter"]
}

return "typed_values"
```
