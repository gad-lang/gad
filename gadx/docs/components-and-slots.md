# Components And Slots

Components are reusable template functions. They can receive positional
arguments, named arguments, and slot content.

## Define A Component

```gadx
@export comp button(label; href="#", kind="primary")
    a.btn[href=href][class="btn--" + kind]
        {= label}
```

Call it:

```gadx ignore
@main
    +button("Read more" ; href="/docs", kind="secondary")
```

## Which Component To Render

`+` takes three kinds of head, and they differ only in how the component is
identified:

```gadx
+button("Read more")            // by name
+lib.kind.card("Read more")     // through a value
+(cfg.comp ?? button)("more")   // by expression
```

The first two read a name — an identifier, optionally a `a.b.c` path — so an
operator cannot appear in them. `+(expr)` exists for when the component is
chosen rather than written: a fallback for what configuration did not set, a
branch, an entry looked up at render time.

Arguments and a call block work the same in all three; the head only decides
which component runs:

```gadx ignore
+(cfg.comp ?? button)("Read more")
    @slot #main
        p filled by the caller
```

See `samples/gadx/comp_call.gadx`.

## `@func` And `@comp`

Both define a template function, and both lower to the same thing: a Gad
function that takes a `slots` named parameter and whose body builds into a
fresh `gadx.Elements()` fragment, which it returns.

That return is the part worth knowing. A `@func` is not a statement that
prints; it is a value. `+name(args)` appends what it returned, and the same
result can be held and appended later, or twice:

```gadx
@func badge(text)
    span[class="badge"] {= text }

@main
    +badge("direct")

    ~ b := badge("held")
    div
        ~ $el += b
        ~ $el += b
```

At runtime the two are the same: a `@func` takes slots and can be filled by a
caller's `@slot #name` block exactly as a `@comp` can. What only `@comp` does
is record its slots on the declaration, which is what the generated docs and
the tooling list; nothing in the lowering reads that.

Where slots surprise people is that they come from the *call*, not from the
file. A helper invoked with `+helper` is called with none, so its defaults
render even when the caller filled a slot of that name on the surrounding
component. Forward them and it resolves:

```gadx ignore
@comp outer()
    @func inner()
        @slot main
            p default

    +inner                       // no slots passed: the default renders
    ~ $el += inner(; slots=slots) // the caller's block reaches it
```

Use `@comp` for a unit a caller composes with slots, and `@func` for a helper
that builds markup. See `samples/gadx/func.gadx`.

## Layout Component

```gadx
@export comp page(title)
    !!! 5
    html[lang="en"]
        head
            title {= title}
        body
            header.site-header
                a[href="/"] Home
            main
                @slot main
            footer Site footer
```

Use it:

```gadx ignore
@main
    +page("About")
        h1 About
        p This content is passed into the main slot.
```

## Named Slots

Component:

```gadx
@export comp shell(title)
    section.shell
        aside
            @slot sidebar
                p Default sidebar
        main
            h1 {= title}
            @slot main
```

Caller:

```gadx ignore
@main
    +shell("Dashboard")
        @slot #sidebar
            nav
                a[href="/reports"] Reports
                a[href="/settings"] Settings
        p Main dashboard content.
```

## Slot Defaults

```gadx
@export comp empty_state(title)
    section.empty
        h2 {= title}
        @slot main
            p Nothing to show yet.
```

If the caller does not pass content, the default slot body is rendered.

## Optional Slots

A slot with no default body is optional: it renders only when the caller
provides content, and nothing otherwise (it compiles to a nullish call
`slots.name?.(super)`). Even an optional slot's override receives a usable
`super` — an empty function — so calling `super` there is always safe and
simply renders nothing.

```gadx
@export comp panel
    section.panel
        @slot header      // optional — omitted when not provided
        @slot main
            p Body
```

## Rendering The Default With `super`

When a caller overrides a slot, its content can render the component's default
by calling `super`. **`super` is auto-injected as the override's first
parameter** — you do not declare or bind it. Just call `super(…)`:

```gadx
@export comp button(label)
    button.btn
        @slot main
            span {= label}

@main
    +button("Save")
        @slot #main
            em ★
            +super          // renders the default <span>Save</span>
```

You may name the first parameter `super` explicitly (for example when you also
declare scope parameters) — it will not be injected twice:

```gadx ignore
        @slot #main(super)
            em ★
            +super
```

For a slot **with** default content, `super` renders that content; for an
**optional** slot (no default), `super` is an empty function, so `super`
renders nothing. Because a scoped slot's default expects its scope arguments,
forward them when rendering the default via `super`, e.g. `+super(item)`.

> **Convention:** call `super` (and any argument-less component) without empty
> parentheses — `+super`, not `+super()`. See
> [conventions.md](conventions.md#componentfunction-calls--omit-empty-parentheses).

## Slot Parameters

A slot may declare parameters (a *scoped slot*): the component supplies the
values when it renders the slot, and the override receives them.

```gadx ignore
@export comp list(items)
    ul
        @for item in items
            li
                @slot item(item)
                    {= item}

@main
    +list(Posts)
        @slot #item(post)
            a[href=post.URL] {= post.Title}
```

An override of a scoped slot still receives `super` as its auto-injected first
parameter. To render the component's default for that item, forward the scope to
`super`:

```gadx ignore
@main
    +list(Posts)
        @slot #item(super, post)
            span.star ★
            +super(post)      // renders the component's default for this item
```

A runnable version of scoped slots and `super` forwarding is in
`samples/gadx/slot_params.gadx`.

## Passing Slots Programmatically

`@slot #name` and `+super` are sugar. A component compiles to a gad function that
takes a `slots` dict, so you can build that dict yourself in a `~~ … ~~` code
block and call the component directly — useful when the set of slots is dynamic.

Each `slots` entry is a slot function whose **first parameter is `super`** (the
component's default for that slot), followed by the slot's scope parameters. A
slot function builds and **returns an `Elements` fragment** (like a component):
create it with `gadx.Elements()`, append content, and `return` it. Unlike `+super`,
a raw `super(…)` call is not rewritten, so it must pass super's own super (an
empty function) as its first argument; its returned fragment is appended with
`$el += super(…)`. The component call's own result is appended with `$el += …`.

```gadx
@export comp list(items;slots={})
    ul
        @for i, it in items
            li
                @slot row(i, it)
                    {=i}: {=it}

@main
    // render every row bold, ignoring the default
    ~~
    $el += list(["a", "b"]; slots={
        row: func(super, i, it) {
            $el := gadx.Elements()
            gadx.Text($el, raw "<b>" + it + "</b>")
            return $el
        },
    })
    ~~

    // prefix each row, then render the default via super (scope forwarded)
    ~~
    $el += list(["a", "b"]; slots={
        row: func(super, i, it) {
            $el := gadx.Elements()
            gadx.Text($el, raw "* ")
            $el += super(func(*_){}, i, it)   // +super(i, it) sugars to this
            return $el
        },
    })
    ~~
```

See `samples/gadx/slots_programmatic.gadx` for a runnable version.

## Dynamic Slot Names

A simple slot name is a bare identifier (`@slot header`, `@slot #header`). A
**dynamic** name is written as a **double-quoted interpolated string**, so a
`{expr}` interpolation is evaluated at render time and used as the `slots[…]`
key. This works for both the declaration and the pass (override):

```gadx ignore
@slot "item[{i}]"        // declaration — one slot per value of i
@slot #"item[{index}]"   // pass — override the slot named item[<index>]
```

(The quoted form is always dynamic — even a constant `@slot "item"` is treated as
an interpolated string, whereas `@slot item` is a plain identifier.) Source
positions inside `{ … }` are preserved, so a runtime error in an interpolated
name reports the correct line.

A component can therefore give each item its own overridable slot:

```gadx ignore
@comp list(items)
    @for i, it in items
        @slot "item[{i}]"(it)
            li {= it }

@main
    +list(Posts)
        @slot #"item[{1}]"(super, it)   // override just the second row
            li.featured {= it }
            +super(it)                  // then render its default
```

### Call-block code and slot names

The `~` / `~~ … ~~` code statements written directly in a component-call block
are **hoisted to the call scope, before the slot-pass declarations**. An
interpolated slot name (and any slot body) can therefore reference the values
they declare:

```gadx ignore
+list(Posts)
    ~ const index = 3
    @slot #"item[{index}]"(super, it)
        li.featured {= it }
    ~ var mark = "★"
    @slot #"item[{4}]"(super, it)
        li {= mark }{= it }
```

A runnable version is in `samples/gadx/slot_dynamic_name.gadx`.

## Card Component

```gadx
@export comp card(title; href="")
    article.card
        h2
            @if href
                a[href=href] {= title}
            @else
                {= title}
        div.card-body
            @slot main
```

Usage:

```gadx ignore
+card(Post.Title ; href=Post.URL)
    p {= Post.Summary}
```

## Component Libraries

Put reusable components in one file:

```text
templates/
├── components.gadx
├── forms.gadx
└── pages/home.gadx
```

Then import what your application resolver supports:

```gadx ignore
@import "components.gadx"
@import "forms.gadx"

@main
    +page("Contact")
        +contact_form
```

## Typed Signatures

The `@comp`, `@func` and `@main` directives accept the full Gad function
signature grammar: parameter types, type parameters (`[T constraint]`) and
return types (`<ret>`). Each is lowered to the corresponding Gad function header,
so the same syntax Gad functions use works verbatim in a template.

### Parameter types

Annotate a parameter with a type; the type is enforced when the component or
function is called.

```gadx
@comp box(title str, count int)
    div.box
        h2 {= title}
        span {= count}

@func add(a int, b int) <int>
    | {= a + b}

@main
    +box("Inbox", 3)
    p Total: {= add(2, 3) }
```

Passing an argument of the wrong type raises a `TypeError` naming the parameter
and both types (`expected int, found str`). Named parameters (after `;`) may
carry both a type and a default:

```gadx
@comp badge(label str; kind str = "info")
    span[class="badge badge--" + kind] {= label}
```

### Nullable parameters and return types

`x? T` takes `nil` too; `<T?>` returns it. Several values are named or not, all
of them: `<tb? array, total int>`.

```gadx
@func find(id? int) <str?>
    ~ return id == nil ? nil : "#" + id

@main
    p {= find(nil) ?? "none"}
    p {= find(7) ?? "none"}
```

What a directive builds is markup, never checked against the type it declares; a
value it returns by `~ return` is. A refused value, like a signature that does
not parse, is told at its line and column in the `.gadx`.

The testable examples: [samples/gadx/signature_test](../../samples/gadx/signature_test.gadx).

### Type unions

Every typed position accepts a **type union** written with `|` — in a parameter
type, a type-parameter constraint and a return type alike. A union member may be
a concrete type, a named interface or an inline `interface { … }`.

```gadx
@func format(v int|str|float) <str>
    | {= str(v) }

@comp cell[T int|uint](v T)
    td {= v}

@func pick(v int|str) <int|str>
    | {= v}
```

### Type parameters

A `[T constraint, …]` list between the name and the parameters introduces type
parameters, as a gad function's do: bound at each call to the type arguments
(`cell[str]("x")`) or inferred from the arguments, else their constraint — which
every binding must satisfy (see gad's `samples/type_parameters.gad`).

```gadx
@func cell[T any](v T) <T>
    | {= v}

@comp list[T str|int](items []T)
    ul
        @for it in items
            li {= it}

@main
    p {= cell("x") }
    +list(["a", "b"])
```

`@func inc[T number](v T)` rejects a non-number argument with
`expected number, found str`.

### Return types

Declare a return type with `<ret>` after the parameter list, as a gad function's
(see gad's `samples/return_types.gad`): one type, a `|` union (`<int|str>`),
nullable (`<int?>`), or several. It documents what the directive writes: what a
directive returns is the markup it builds, which is never checked against it; a
value returned by code (`return x`) is.

```gadx
@func total(items array) <int>
    | {= len(items) }

@func idOrName(v int|str) <int|str>
    | {= v }
```

### The `@main` entry point

`@main` is **sugar for `@comp main`** — a component named `main` that the module
invokes for you. It takes the same typed signature, and its parameters are the
`main` component's **own parameters**, *not* template globals. Since the module
calls `main()` with no arguments, give a parameter a **default** (a defaulted
parameter is named, so it needs the leading `;`):

```gadx
@main(; user = "guest", count = 0)
    p Hello {= user}, you have {= count} messages
```

For values injected by the host, declare a `@global` (or a module `@param`) —
they are visible inside `@main`'s body as free variables:

```gadx ignore
@global user
@param (count = 0)
@main
    p Hello {= user}, you have {= count} messages
```

See [Main Block](./syntax.md#main-block) for the full rules and return model.

Source positions of every signature part — parameter identifiers, parameter
types, type parameters and return types — are preserved back to the exact
offsets in the `.gadx` source, so type errors and editor navigation land on the
right token. See [Source Positions](./source-positions.md).

## Composition Guidelines

- Use components for repeated markup, not one-off tags.
- Use slots for page layout, cards, panels, and custom item rendering.
- Keep data shaping in Go when possible.
- Pass trusted rich HTML as `gad.RawStr`; pass regular strings as `gad.Str`.
