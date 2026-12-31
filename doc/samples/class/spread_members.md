
# Members given at run time (`**Expr`)

A class body item `**Expr` adds the members EXPR gives when the class is
declared, after the members it declares — for what is only known then: the
modules a glob import found, the options a plugin brings. A class may have
several; they are applied in order.

EXPR is a **dict** (or a key-value array) with any of:

| Key | Holds |
| --- | --- |
| `fields` | the fields, as a declared class gives them: a name to its default, or to a **spec** |
| `methods` | the methods: an array of named functions, `name(this, …) => …`, or a dict of a name to a function or to a **spec** |
| `props` | the properties: a dict of a name to `func { (this) => … }` (the getter, and setters by type) or to a **spec** |

A field spec is a key-value array `(; types=[…], nullable=true, meta=(; …),
default=…)`: the types the field accepts (enforced as a declared field's are),
whether it accepts nil, its `[k=v]` metadata and its default.

Fields given as a **dict** come in the order of their names (a dict has no
order of its own); given as a **key-value array** `(; …)`, in its order. The
declared fields always come first.

An interface takes `**Expr` too, with `fields`, `methods`, `props` and
`funcs`: see [interfaces](../interfaces.gad#members-given-at-run-time--expr).

## Fields

```gad
defaults := {columns: 3, rows: 2}
class Grid {
    name str = "grid"
    **{fields: defaults + {gap: 8}}
}
g := Grid(; rows = 4)
[g.name, g.columns, g.rows, g.gap, collect(keys(Grid.@fields)) |> sort]
= ["grid", 3, 4, 8, ["columns", "gap", "name", "rows"]]
```

## Typed fields: the spec

```gad
extra := {fields: (;
    title=(; types=[str], nullable=true, meta=(; label="Title")),
    size=(; types=[int], default=10),
)}
class Box {
    **extra
}
rejects := func(f) { try { f(); return false } catch { return true } }
[
    Box().title,                          // nullable: nil
    Box().size,                           // its default
    Box(; title = "a", size = 2).size,
    rejects(() => Box(; size = "big")),   // field "size" expects int
]
= [nil, 10, 2, true]
```

## Methods and properties

```gad
class Counter {
    n int = 0
    **{methods: [twice(this) => this.n * 2]}
    **{props: {label: func { (this) => "counter " + str(this.n) }}}
}
c := Counter(; n = 21)
[c.twice(), c.label]
= [42, "counter 21"]
```

## Metadata

The spec of each kind of member takes its metadata — read as `@meta`, as that of
a declared one —, a dict (by its keys, sorted) or a key-value array (in its
order):

| Member | Its spec |
| --- | --- |
| a field | `(; types=[…], nullable=true, default=…, meta={…})` — always a key-value array: a **dict** is the default of the field |
| a method | `{handlers: fn, meta: {…}}` — a function, or an array of them (its overloads) |
| a property | `{get: fn, set: fn, meta: {…}}` — `set` may be an array, a setter by type |

```gad
class Item {
    **{
        fields: {size: (; types=[int], default=2, meta={label: "Size"})},
        methods: {twice: {handlers: (this) => this.size * 2, meta: {help: "size, twice"}}},
        props: {
            half: {
                get: (this) => this.size / 2,
                set: (this, v int) => { this.size = v * 2 },
                meta: {label: "Half"},
            },
        },
    }
}
item := Item()
item.half = 5
[
    item.size, item.twice(), item.half,
    str(Item.@fields.size.@meta),
    str(Item.@methods.twice.@meta),
    str(Item.@props.half.@meta),
]
= [10, 20, 5, "(;label=\"Size\")", "(;help=\"size, twice\")", "(;label=\"Half\")"]
```

## Built from what a glob import found

```gad
// what `import("./plugins/*")::dict` gives: a module by name
plugins := {pt: {lang: "pt"}, en: {lang: "en"}}
langFields := {}
for name, _ in plugins {
    langFields[name] = (; types=[bool], default=false)
}
class Languages {
    **{fields: langFields}
}
l := Languages(; pt = true)
[l.en, l.pt, collect(keys(Languages.@fields)) |> sort]
= [false, true, ["en", "pt"]]
```

## Nothing to add

A `nil` spread adds nothing; any other value that is not a dict or a key-value
array is an error.

```gad
class Plain {
    a = 1
    **nil
}
[Plain().a, collect(keys(Plain.@fields))]
= [1, ["a"]]
```

## Example — `spread_members.gad`

```gad
example spread_fields {
    defaults := {columns: 3, rows: 2}
    class Grid {
        name str = "grid"
        **{fields: defaults + {gap: 8}}
    }
    g := Grid(; rows = 4)
    [g.name, g.columns, g.rows, g.gap, collect(keys(Grid.@fields)) |> sort]
    = ["grid", 3, 4, 8, ["columns", "gap", "name", "rows"]]
}

example spread_spec {
    extra := {fields: (;
        title=(; types=[str], nullable=true, meta=(; label="Title")),
        size=(; types=[int], default=10),
    )}
    class Box {
        **extra
    }
    rejects := func(f) { try { f(); return false } catch { return true } }
    [
        Box().title,                          // nullable: nil
        Box().size,                           // its default
        Box(; title = "a", size = 2).size,
        rejects(() => Box(; size = "big")),   // field "size" expects int
    ]
    = [nil, 10, 2, true]
}

example spread_methods {
    class Counter {
        n int = 0
        **{methods: [twice(this) => this.n * 2]}
        **{props: {label: func { (this) => "counter " + str(this.n) }}}
    }
    c := Counter(; n = 21)
    [c.twice(), c.label]
    = [42, "counter 21"]
}

example spread_meta {
    class Item {
        **{
            fields: {size: (; types=[int], default=2, meta={label: "Size"})},
            methods: {twice: {handlers: (this) => this.size * 2, meta: {help: "size, twice"}}},
            props: {
                half: {
                    get: (this) => this.size / 2,
                    set: (this, v int) => { this.size = v * 2 },
                    meta: {label: "Half"},
                },
            },
        }
    }
    item := Item()
    item.half = 5
    [
        item.size, item.twice(), item.half,
        str(Item.@fields.size.@meta),
        str(Item.@methods.twice.@meta),
        str(Item.@props.half.@meta),
    ]
    = [10, 20, 5, "(;label=\"Size\")", "(;help=\"size, twice\")", "(;label=\"Half\")"]
}

example spread_glob {
    // what `import("./plugins/*")::dict` gives: a module by name
    plugins := {pt: {lang: "pt"}, en: {lang: "en"}}
    langFields := {}
    for name, _ in plugins {
        langFields[name] = (; types=[bool], default=false)
    }
    class Languages {
        **{fields: langFields}
    }
    l := Languages(; pt = true)
    [l.en, l.pt, collect(keys(Languages.@fields)) |> sort]
    = [false, true, ["en", "pt"]]
}

example spread_nil {
    class Plain {
        a = 1
        **nil
    }
    [Plain().a, collect(keys(Plain.@fields))]
    = [1, ["a"]]
}
```
