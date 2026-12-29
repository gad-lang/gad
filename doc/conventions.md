# Conventions

[← Back to Get Started](getting-started.md)

This document covers two things: how identifiers are **named** in Gad's builtins
and standard library, and the **code layout** the formatter (`gad fmt` / the
`node.Code` writer) applies. See [Formatting](formatting.md) for the `gad fmt`
command, its flags and the `.gad/gad.yaml` config.

## Naming

These conventions describe how identifiers are named in Gad's builtins and
standard library, so that the API reads consistently. "Specific names" that are
established acronyms (e.g. `URL`, `ID`, `HTTP`) keep their conventional upper
casing, following the Go convention.

| Kind | Case | Examples |
|------|------|----------|
| **Primitive type names** | lowerCamelCase (never PascalCase) | `int`, `uint`, `float`, `str`, `rawStr`, `bytes`, `char`, `bool`, `time`, `date`, `duration` |
| **Other (non-primitive) type names** | PascalCase (or an upper acronym) | `Location` |
| **Constant names** | PascalCase (or an upper acronym) | `time.Hour`, `time.January`, `time.RFC3339`, `time.Type` |
| **Module names** | snake_case | `time`, `strings`, `fmt`, `encoding/base64` |
| **Function / method / property names** | lowerCamelCase (or an upper acronym) | `time.now`, `time.durationString`, `t.year()`, `t.unixNano()` |

### Notes

* A **primitive type** is a built-in value type (`int`, `str`, `time`, `date`,
  `duration`, …); its name is always lowercase. A non-primitive wrapper type
  such as `Location` is PascalCase.
* **Constants** are PascalCase even inside a module whose functions are
  lowerCamelCase — e.g. the `time` module exposes `time.now()` (function) and
  `time.Hour` / `time.RFC3339` (constants).
* **Acronyms** keep their conventional casing as a unit: `URL`, not `Url`;
  `RFC3339`, not `Rfc3339`.

## Idioms

Style recommendations for writing idiomatic Gad (beyond what the formatter
enforces).

* **Access a property through its `.v` field, not an explicit call.** For a
  [property](samples/31_properties.md) `x`, prefer `x.v` / `x.v = n` over `x()` / `x(n)`.
  It reads as a value rather than a call and costs the same — `.v` invokes the
  same accessor with no extra call overhead (reads are even marginally cheaper;
  see the benchmark in [Properties](samples/31_properties.md)). Reserve
  the call form for props with typed/overloaded setters that you dispatch by
  argument type.

  ```go
  prop x { () => v; (n) { v = n } }

  x.v = 10   // preferred
  x.v        // preferred
  // x(10) / x()  — equivalent, but call-style; avoid for plain value access
  ```

## Code Layout

These rules describe the source layout the formatter produces.

### Declarations

Declaration statements (`var`, `const`, `global`, `param`) share one layout.

#### Single declaration: no parentheses

A declaration of a single spec is written **without** parentheses:

```gad
var x
const Pi = 3.14159
global state
```

Never `var (x)` — the formatter rewrites it to `var x`. This applies to every
declaration keyword.

#### Group declaration: parentheses

Two or more specs are grouped in parentheses. Short groups stay on one line:

```gad ignore
var (x, y)
var (x = 1, y = 2)
const (Min = 0, Max = 10)
```

#### Grouping order

When a group mixes specs with and without an initial value, put the
value-less declarations **first**:

```gad ignore
var (
    // group declarations without value as first
    a, b, c
    d, e
    f = 1
    g = 2
    r = 1, s = 2
    t, u = 3, 4
    v, w, x, y = expr      // destructuring
    (a1, a2; a3, **r) = expr
)
```

Avoid mixing alignment and irregular spacing:

```gad
// bad
var ( a, b, c
    d, e
    f = 1,  g = 2
)
```

### Class bodies

A class is **ordered**: `gad fmt` keeps its fields, parents (`*Parent`,
`*Parent: Alias`), mixins (`use A, B`) and spreads (`**Expr`) in the order
they are declared — several of each, in any order —, and the class's
`@flat` lists its fields in that order. After them, in this order:

1. `this { … }` — a mixin's interface;
2. `props { … }`, by name;
3. `new { … }`;
4. `methods { … }`, by name.

A member's `[k=v, …]` metadata is written on the line **above** it, and the
member on its own line; so is a class's, above the class:

```gad ignore
[label="Grid"]
class Grid {
    *Base
    name
    [label="Columns", hint="1 to 6"]
    columns int
    [label="Gap"]
    gap = 8
    rows int = 2
    **extra
    props {
        area() => this.columns * this.rows
}
    methods {
        resize(this, n) => this(; columns=n)
}
}
```

A field typed by an anonymous class (`a class { … }`) is written the same way,
its own body in the same order, one level in.

A spread is written `**Expr`, with no space between the `**` and the
expression — `**extra`, `**{fields: …}`; `** Expr` is accepted, and the
formatter writes it without the space.

### Interface bodies

The same rule orders an interface body — an interface's fields have no
defaults, so their groups are two:

1. the parents (`*Parent`), as declared;
2. the **fields**, each group in alphabetical order of the name:
   1. untyped — `color`;
   2. typed — `name? str`, `sides int`;
3. `**Expr` — members given at run time, as declared;
4. the accessors — `get name`, `set name`, `prop name` —, by name;
5. the methods, by name;
6. `**<rest>` — the rest capture (the keys the interface does not name);
7. `funcs { … }` — the context functions.

```gad ignore
interface Shape {
    *Base
    color
    name? str
    [label="Sides"]
    sides int
    **extra
    get label str
    area() <float>
    **<rest>
    funcs {
        draw <(x int, _ @self)>
}
}
```

### The order of the fields

The order of the fields is the order the class has them in — `RawFields`, an
instance's keys, a form drawn from the class —: once formatted, it is the
canonical one. Declare a class with that in mind: a field that must come first
is the first of its group by name, or of an earlier group.

### Splitting to new lines

List-like constructs — declaration specs, call arguments, array items, dict
items, key-value arrays and named parameters — are either kept inline or split
one-per-line. The formatter chooses between two modes:

- **Force all to new lines** — when the corresponding
  `CodeWriteContextFlagFormat*InNewLine` flag is set (this is what `gad fmt`
  uses via `CodeWriteContextFlagFormat`), every item goes on its own line:

  ```gad
  var (
      x
      y
  )
  ```

- **Column-aware (`NEW_LINE_CALC`)** — items are wrapped only when the rendered
  line would exceed `ctx.MaxColumns`; otherwise they stay inline (`var (x, y)`,
  `[1, 2, 3]`). Short constructs are left compact.

When items are split one per line, the newline **is** the separator: no comma is
written between items (and none trails the last). Inline lists keep the `, `
separator.

```gad ignore
// inline: comma-separated
x := [1, 2, 3]
d := {a: 1, b: 2}

// wrapped: newline-separated, no commas
x := [
    1
    2
    3
]
d := {
    a: 1
    b: 2
}
```

### Greedy overflow wrapping

Some constructs use the **overflow rule** instead of one-item-per-line under
`NEW_LINE_CALC`: the items are **packed greedily** onto each line and continue on
a new line only when the *next* item would overflow `ctx.MaxColumns`. A
newline-separable item carries **no comma** at the break (commas still separate
items that share a line). The constructs and whether their continuation lines get
an extra indent level:

| Construct                              | Separator | Extra indent on continuation |
|:---------------------------------------|:----------|:-----------------------------|
| array items                            | `, `      | no                           |
| key-value array items                  | `, `      | no                           |
| value-less declaration groups          | `, `      | no                           |
| function header / call params          | `, `      | no                           |
| named params / args                    | `, `      | no                           |
| type unions (params, returns)          | ` \| `    | yes                          |
| match arm conditions                   | `, `      | yes                          |

```gad ignore
// array / key-value array / value-less declaration: no extra indent
x := [
    1, 2, 3, 4
    5, 6, 7, 8
]
var (
    a, b, c, d, e
    f, g, h
)

// function/call params pack greedily; `;` introduces the named section inline
f(
    aa, bb; xx=1
    yy=2, zz=3, ww=4
)
```

A type union keeps its `|` connector at the break (the newline cannot separate
union members), so a wrapped union line ends with a trailing ` |`. The named
parameter section is introduced by `; `, which is preserved when it falls at a
line break.

### Function and call parameters

Function declaration parameters and call arguments wrap with the
[greedy overflow rule](#greedy-overflow-wrapping) (a comma is optional; the
newline separates them), the named section introduced by `; `. Two extra rules
apply:

- A **typed parameter keeps its ident and type on the same line** (`a int`).
  `a` and `int` on separate lines are two parameters, not a typed one.
- A **type union is spaced around each `|`** when it stays on one line:
  `a int | bool | string`. A single space always precedes the `|`; a trailing
  space follows it **only when the next type is on the same line**.
- When a parameter's **type union is too wide** for the line, the types wrap
  **greedily** (see [Greedy overflow wrapping](#greedy-overflow-wrapping)): they
  are packed onto the line and continue on the next line only when the next type
  would overflow. A wrapped line ends with a trailing `|` (no space after it) and
  the continuation is indented one extra level:

  ```gad ignore
  func(
      verylongname int | boolean |
          string | number
      b int
  )
  ```

### Function return types

A function's return-type list is written in angle brackets after the
parameters: ` <T1, T2, ...>`. Each return type follows the same **union spacing**
rule as parameters — a space around each `|` when it stays on one line:

```gad ignore
func() <x int | bool, y str> {
    return 1, "a"
}
```

A nullable one has its `?` after the name (`<x? int | bool>`), or after the type
when it has none (`<int | bool?>`).

### Match arms

A `match` stays inline while it fits the line budget. When it overflows
(column-aware `NEW_LINE_CALC`), or when the force flag is set, it switches to the
multi-line layout:

- **One arm per line**, separated by the newline — **no comma between arms**.
- Within an arm, the **conditions wrap greedily**: they are packed onto the line
  and continue on a new line only when the next condition would overflow
  `ctx.MaxColumns`. A continuation line is indented **one extra level** (`\t`)
  and is **not** preceded by a comma; conditions sharing a line keep the `, `
  separator. The arm's `: result` / `{ body }` follows the last condition.

```gad ignore
match i {
    1, 2, 3
        4, 5, 6
        7, 8 {}
}
```

When **every** non-else arm's conditions are primitive literals of one comparable
kind (all numeric, or all string), the formatter **sorts** them ascending — the
conditions within each arm and the arms themselves — keeping the `else` arm last:

```gad ignore
// match n { 3: "c", 1: "a", 2: "b", else: "z" }  formats as:
match n { 1: "a", 2: "b", 3: "c", else: "z" }
```

Arms with non-primitive conditions (identifiers, expressions) keep their source
order.

### Assign-to-type operator (`::`)

Write `::` **tightly**, with no spaces around it, and **without** redundant
grouping parentheses — it is left-associative, so a chain reads `v::A::B`, not
`(v::A)::B`:

```gad ignore
x := v::int              // not `v :: int`
y := v::A::B             // not `(v::A)::B`
```

Keep parentheses only where they change meaning: around a lower-precedence left
operand (`(a + b)::int`, since `::` binds tighter than `+`) and around a `::`
expression used as the base of a `.`/`[]`/`()`/slice, which bind tighter still
(`(v::T).method()`, not `v::T.method()`). The formatter applies these rules
automatically.

## Doc comments

Doc comments document an identifier, declaration, or `func`/`met`/`meti`/`prop`
statement. Their contents are **Markdown** (safe HTML allowed). They differ from
regular `//` and `/* */` comments: a doc comment is *attached* to an AST node's
`Doc` field, while ordinary comments are only preserved for formatting.

### Forms

| Form         | Syntax                       | Example                                  |
|--------------|------------------------------|------------------------------------------|
| `SINGLE`     | `/// text` on its own line    | `/// the pi value`<br>`pi = 3.14`         |
| `INLINE`     | `IDENT /// text` (no value)   | `var pi /// the pi value`                 |
| `INLINE_VALUE` | `IDENT = EXPR /// text`     | `const pi = 3.14 /// the pi value`        |
| `BLOCK`      | `/**` … `**/` fenced block    | `/**`<br>`the pi value`<br>`**/`          |
| `ROOT_BLOCK` | `/***` … `***/` fenced block  | `/***`<br>`module overview`<br>`***/` (file level only) |

### Attachment rules

- A `SINGLE`/`BLOCK` doc on the line **directly above** a target is its
  *lead* doc and links to that target. Inside a `const (...)`/`var (...)` group it
  links to the following **spec/ident** (`ValueSpec.Doc`); at statement level it
  links to the `GenDecl`/`FuncExpr`.
- A **blank line** between the doc and the next statement **detaches** it: a
  detached `BLOCK` documents the module/section, not the next statement.
- A `ROOT_BLOCK` never documents a statement (see below).
- `INLINE`/`INLINE_VALUE` docs trail the target on the **same line** and link to its
  ident; they apply only when there is no lead doc.
- A doc trailing a multi-ident value-less spec (`f, g /// ...`) is invalid and is a
  parser error.

### Choosing the form

- A doc that fits on **one line** is written as a `SINGLE` `///`, not a
  `/** … **/` block: a short block is simplified to `///`. This holds at every
  level — declarations, class/interface members, methods, enum items — and the
  formatter applies it to an **attached** block on its own.

  ```gad ignore
  /** what the shape is **/      // short: simplify …
  describe() => "shape " + this.name

  /// what the shape is          // … to a single line
  describe() => "shape " + this.name
  ```

- Keep a `BLOCK` for a doc that needs **more than one line** — several sentences,
  lists, tables, code fences — and for a **detached** block (a blank line after
  it), which documents the module or section and always stays a `/** … **/`.
- Simplifying never moves a doc: the `///` stays on the line directly above its
  target (with any `[k=v]` metadata block between them), so it stays attached.

### Root comments (`/*** … ***/`)

A `ROOT_BLOCK` is the **file's** comment — the documentation of the module or
partial as a whole — never a statement's. It keeps its three-star form: the
formatter does not turn it into a `/** … **/` block, nor simplify it to `///`,
however short it is.

Every module **opens with a root comment** that describes it **briefly** — what
the module is and what it is for, in a few lines. Further root comments may
follow **along the module**, each giving the context of the source code that
follows it (one per part of a long file, say). They are all at **file level**
(never inside a block), and the documentation generator **merges** them, in file
order, into the module's documentation.

- **No statement right before it**: it is the first thing in the file (after
  a shebang or a `# gad: …` directive, if any), or a **blank line** separates it
  from the statement above.
- **No statement right after it**: a **blank line** follows it (or nothing,
  ending the file), so it can never read as the lead doc of the next statement.

```gad ignore
/***
# Config

The application settings.
***/

appName := "Gadapp"

/***
## Limits

The bounds the server enforces.
***/

maxUsers := 100
```

### Format rules (applied by `WriteCode`)

- A `SINGLE` doc that is **long** (per `NEW_LINE_CALC`) is rewritten as a `BLOCK`.
- A `BLOCK` doc that is **short** (per `NEW_LINE_CALC`) is rewritten as `SINGLE`.
- Contents are auto-formatted with the Markdown formatter.
- When `SINGLE` or `BLOCK`, a newline is inserted **after** the target when needed
  to separate it from following code.

## Verified snippets (`example`)

Documentation pulls real, **verified** code out of the source instead of copying
it by hand. A snippet is an `example NAME { … }` block of the language:

````gad ignore
/**
# Greeting

@snippet greet
**/

greet := func(name) => "hi " + name    // context: before the example

example greet {
    println(greet("Gad"))
    greet("Ana")
    = "hi Ana"           // the value of the statement before
}
<<< hi Gad               // all the example printed
````

`@snippet NAME` in a doc comment (the module header or a symbol's doc) is
replaced by a fenced block holding the example's body — without its braces,
dedented — and the output checks written right after its `}`. The checks are
the language's (below), shown as written. `gad doc` verifies them by **running
the file once** with checks on (skip with `--no-doctest`), and `make verify`
regenerates `doc/samples`, so a documented result can never drift from what
the code does. Check one file with `gad doc --no-save FILE` — it exits non-zero
on a failing check, with its line.

### Inline checks (`=`, `<<<`)

A check is a line of its own where a statement starts, in a snippet, a
` ```gad ` fence of a doc comment, a `_test.gad`/`_test.gadx` file — anywhere:

| Check | Verifies |
|---|---|
| `= EXPR` | the value of the statement before it, as `str(…)`, is `str(EXPR)` |
| `<<< text` | the output since the previous output check is `text` (`\n`, `\t`, `\\` escaped; it runs to the end of the line: no comment after it) |
| `<<<`⏎ lines ⏎`>>>` | the same, the lines between (indented as the code around them) |
| `<<<` right after an example's (or a block's) `}` | **all** it printed, whatever checks are inside it |

```gad ignore
fmt.printf("%d!", 5)
= 2                  // the return first (right after the statement)
<<< 5!
```

A statement that returns and prints is checked on both: the return first, then
the output — a value check does not take the output. Outside a test, an example
or a doc fence (`gad run`, an embedding host) a check compiles to nothing. See
[inline checks](samples/testing/inline_checks_test.md).

### The Markdown files

The `.md` files `gad doc` does not make — `README.md`, `doc/*.md`,
`doc/stdlib/*.md`, `gadx/README.md`, `gadx/docs/*.md` — are tested too:
`gad test FILE.md` runs each ` ```gad `, ` ```gadt ` and ` ```gadx ` fence
(exactly three backticks) on its own, its checks on, and `make verify` runs
them (`make test-md`) after regenerating the docs, before each commit. A
fragment that is not meant to run — a partial snippet, a syntax illustration,
code that shows an error, an embedding host's — is tagged ` ```gad ignore `.

### Rules that are easy to miss

- **The file runs top to bottom, once.** An example's code is of the scope
  around it: a later example uses an earlier one's definitions (its context,
  not rendered with it), and the code after the examples too. Each example
  opens a scope of its own, so a later one may declare a name again.
- **`=` checks the statement right before it**: an expression, an assignment
  or a definition (`x := 10`: `10`); after any other statement it is a compile
  error. The expected value is code of the example, so it may name its locals.
- **Values compare as `str`**: `1u` and `1`, `` `a` `` and `"a"` print alike, so
  they pass for each other; check the type itself when it matters
  (`= typeName(x)`).
- **A multi-line `<<<` keeps the indentation of its lines inside it** (the
  indentation of the `<<<` line itself is removed), and blank edge lines and
  trailing spaces are dropped — so output that starts indented matches.
- **Relative paths resolve against the documented file's directory**:
  `import("./sibling.gad")` and `embed("data/x.txt")` work as they do when the
  file runs.
- **Output must be deterministic.** A dict's iteration order is unspecified, so
  a check that prints dict entries passes or fails at random — iterate with
  `iterator(d; sorted)`, or check the dict as a value (`= {a: 1}`).
- **A `[ … ]` right above a declaration is its metadata.** An array expression
  on the line directly before `class`/`interface`/`func`/… reads as that
  declaration's `[k=v]` block; separate them with a blank line.
- **A prose doc comment belongs outside the example**: a `/** … **/` with the
  page's text (a heading, a section) is read as prose only at the top level.

### Which samples use them

Every hand-written `samples/*.gad` page documents its examples with `example`
blocks.
The exceptions are the generated API stubs (`samples/builtins.gad`,
`samples/types.gad`, `samples/stdlib/*.gad`, rebuilt by `go generate` from Go
doc comments — edit those comments, not the stub), the `*_test.gad` files
(already assertions, run by `gad test`), and pages that cannot run standalone
(command-line argv, template mode, imported modules/partials).
