# main

main.gad — imports the sibling source modules in this directory.

Run from the repo root:  gad run samples/modules/main.gad
See doc/modules.md for detailed documentation.

## Importing a module

`import("./mathx.gad")` runs the module (resolved relative to this file) and
returns its exports: plain bindings, functions and the entries of an exported
dict.

```gad
mathx := import("./mathx.gad")
[mathx.pi, mathx.square(7), mathx.cube(3), mathx.circleArea(2), mathx.rectArea(3, 4)]
= [3.141592653589793, 49, 27, 12.566370614359172, 12]
```

## The import statement

`@import` — the form the templates (gadx) write — is the same import, as a
statement: `@import "m" as name` binds the module, `@import { a, b: c, d = 1 }
from "m"` its exports, as a curly destructuring does (a key, a key bound to
another name, a default when the module has none of it).

```gad
@import "./mathx.gad" as mx
@import { square, cube: cubed, tau = 6.28 } from "./mathx.gad"
[mx.square(3), square(4), cubed(2), tau]
= [9, 16, 8, 6.28]
```

## Names without an extension

A module name may omit its extension: `import("./mathx")` loads the first
source that exists, in the importing file's dialect order — `.gad`, `.gadt`,
`.gadx`; from a `.gadx` file `.gadx` first, then `.gad`, `.gadt`. The same holds
for `include`.

```gad
m := import("./mathx")                  // resolves ./mathx.gad
m.square(4)
= 16
```

## Modules already compiled (`.gadb`)

A module may be **already compiled**: its bytecode encoded in a `.gadb`
file. Imported, it is not compiled again — it is **linked** into the program
(its constants after the program's, every index it holds moved), and run by
the program's VM like any module. A name without an extension finds the
`.gadb` first — `import("./mathx")` takes `mathx.gadb` over `mathx.gad` —,
while it is not older than its source.

`gad run --write-bytecode` (or `importers.FileImporter{WriteBytecode: true}`
when embedding) writes it, as Python writes a `.pyc`: each module imported
from a `.gad`, `.gadt` or `.gadx` file is compiled on its own and written
beside it as `.gadb`. The modules it imports are imported by the program that
links it, by their names.

A `.gadb` keeps the builtins it was compiled with: a program links it only
when they are its own (else it is an error — compile it again). Embedding Go
gives one from source with `encoder.CompileModule(name, src)`, and imports it
with `encoder.BytecodeModule(data)` (a module of a `ModuleMap`).

## Module parameters

Named import args set the module's `param (…)`. A module runs once and is then
cached, so the params apply on its first import.

```gad
pt := import("./exports.gad"; lang="pt")
[pt.language, pt.greet("Gad")]
= ["pt", "Olá, Gad!"]
```

## Exported constants

`export const NAME = value` is a constant on both sides: the module uses it as
any other of its consts (`fits` reads `mask`), and an importer reads it but may
not assign to it.

```gad
codes := import("./exports.gad")
assign := func() {
    try { codes.mask = "#"; return "assigned" } catch e { return e.message }
}
[codes.mask, codes.digits, codes.fits("123-45"), assign(), codes.mask]
= ["###-##", 5, true, "cannot assign to constant mask (use .@consts)", "###-##"]
```

## Exported properties

Member access on a module that exports a property delegates to its
getter/setter (`count` clamps at 0). A live binding (`export prop total = 0`)
shares one module variable between external and internal writes.
`reflect.get` reads the exported `Prop` object itself (the getter is not run).

```gad
counter := import("./exports.gad")
seen := [counter.count]           // 0 (getter)
counter.count = 5                 // setter
counter.inc()                     // bumps count and total
seen += counter.count             // 6
counter.count = -3                // the setter clamps at 0
seen += counter.count             // 0

counter.total = 10                // external write to the live binding
counter.inc()                     // internal write (+1)
[seen, counter.total, typeName(reflect.get(counter, "count"))]
= [[0, 6, 0], 11, "Prop"]
```

## Importing many modules with a glob

A module name holding a glob meta character (`*`, `?`, `[…]`) imports **every
matching module** and yields an **array** of them, sorted by path. `*` matches
within one directory level and a `**` segment any number of them
(`./plugins/**/*.gad`). The pattern resolves like any import name (a `./`
pattern against this file's directory), a pattern matching nothing yields `[]`,
and the importing file itself is never matched. Other named args are the
module params, passed to each module.

```gad
// en.gad and pt.gad, sorted; `punct` is their module param (the first import of
// a module applies its params, like any import)
plugins := import("./plugins/*.gad"; punct=".")
[
    [p.lang for p in plugins],
    [p.greet("Gad") for p in plugins],
    import("./no_such_dir/*.gad"),                    // no match: []
]
= [["en", "pt"], ["Hello, Gad.", "Olá, Gad."], []]
```

The matches can be narrowed by the same filters `embed` takes, prefixed with `@`
because an import's named args are otherwise module params:

| Named arg      | Keeps / drops the files whose…                        |
|----------------|-------------------------------------------------------|
| `@includes`    | base name or relative path matches one of the globs   |
| `@excludes`    | … drops those matching one of the globs               |
| `@includes_re` | relative path matches one of the regular expressions  |
| `@excludes_re` | … drops those matching one of the regular expressions |

Each takes a string or an array of strings (literals — they are applied at
compile time); the relative path is the one below the pattern's static
directory (`./plugins/`).

**Test files are skipped by default**: a `*_test` file (`plugins_test.gad`) only
matches when an include that names `_test` itself selects it —
`@includes=["*_test.gad"]` or `@includes_re=["_test"]`. A generic include such
as `*.gad` does not bring it back.

```gad
langs := func(mods) => [m.lang for m in mods]
[
    langs(import("./plugins/*.gad"; @excludes=["pt.gad"])),
    langs(import("./plugins/*.gad"; @includes_re=["^p"])),     // pt.gad (not the test file)
    langs(import("./plugins/*.gad"; @includes=["*_test.gad"])), // only the test file
    langs(import("./plugins/*.gad"; @includes=["*.gad", "*_test.gad"])),
]
= [["en"], ["pt"], ["test"], ["en", "test", "pt"]]
```

A glob whose last segment has no extension names **modules**, like an import
without one: `./plugins/*` matches only Gad sources, by name, and a name
present in several dialects resolves in the order above (one module per
name).

## A dict of modules (`::dict`)

Cast to `dict`, a glob import compiles **directly** to a dict — no array is
built and converted — keyed by each module's name: its path below the
pattern's static directory, without the extension (`en`, `sub/extra`). Filters
and params work as before.

```gad
greeters := import("./plugins/*")::dict  // plugins_test.gad is a test file: skipped
[
    sort(collect(keys(greeters))),
    greeters.pt.lang,
    typeName(greeters),
]
= [["en", "pt"], "pt", "dict"]
```

## Example — `main.gad`

```gad
example import_stmt {
    @import "./mathx.gad" as mx
    @import { square, cube: cubed, tau = 6.28 } from "./mathx.gad"
    [mx.square(3), square(4), cubed(2), tau]
    = [9, 16, 8, 6.28]
}

example import_module {
    mathx := import("./mathx.gad")
    [mathx.pi, mathx.square(7), mathx.cube(3), mathx.circleArea(2), mathx.rectArea(3, 4)]
    = [3.141592653589793, 49, 27, 12.566370614359172, 12]
}

example import_params {
    pt := import("./exports.gad"; lang="pt")
    [pt.language, pt.greet("Gad")]
    = ["pt", "Olá, Gad!"]
}

example import_const {
    codes := import("./exports.gad")
    assign := func() {
        try { codes.mask = "#"; return "assigned" } catch e { return e.message }
    }
    [codes.mask, codes.digits, codes.fits("123-45"), assign(), codes.mask]
    = ["###-##", 5, true, "cannot assign to constant mask (use .@consts)", "###-##"]
}

example import_props {
    counter := import("./exports.gad")
    seen := [counter.count]           // 0 (getter)
    counter.count = 5                 // setter
    counter.inc()                     // bumps count and total
    seen += counter.count             // 6
    counter.count = -3                // the setter clamps at 0
    seen += counter.count             // 0

    counter.total = 10                // external write to the live binding
    counter.inc()                     // internal write (+1)
    [seen, counter.total, typeName(reflect.get(counter, "count"))]
    = [[0, 6, 0], 11, "Prop"]
}

example import_glob {
    // en.gad and pt.gad, sorted; `punct` is their module param (the first import of
    // a module applies its params, like any import)
    plugins := import("./plugins/*.gad"; punct=".")
    [
        [p.lang for p in plugins],
        [p.greet("Gad") for p in plugins],
        import("./no_such_dir/*.gad"),                    // no match: []
    ]
    = [["en", "pt"], ["Hello, Gad.", "Olá, Gad."], []]
}

example import_glob_filters {
    langs := func(mods) => [m.lang for m in mods]
    [
        langs(import("./plugins/*.gad"; @excludes=["pt.gad"])),
        langs(import("./plugins/*.gad"; @includes_re=["^p"])),     // pt.gad (not the test file)
        langs(import("./plugins/*.gad"; @includes=["*_test.gad"])), // only the test file
        langs(import("./plugins/*.gad"; @includes=["*.gad", "*_test.gad"])),
    ]
    = [["en"], ["pt"], ["test"], ["en", "test", "pt"]]
}

example import_no_ext {
    m := import("./mathx")                  // resolves ./mathx.gad
    m.square(4)
    = 16
}

example import_glob_dict {
    greeters := import("./plugins/*")::dict  // plugins_test.gad is a test file: skipped
    [
        sort(collect(keys(greeters))),
        greeters.pt.lang,
        typeName(greeters),
    ]
    = [["en", "pt"], "pt", "dict"]
}

return mathx.square(7)
```
