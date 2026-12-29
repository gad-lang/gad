# Embedding Gad in Go

[← Back to Get Started](getting-started.md)

Gad is built to be embedded. A script is compiled to a `Bytecode` object and
then run on a `VM`. This chapter shows the minimal flow and the common
extension points.

## Minimal Example

```go
package main

import (
	"fmt"

	"github.com/gad-lang/gad"
)

func main() {
	script := `
param *args
global multiplier
return [x * multiplier for x in args]
`
	builtins := gad.NewBuiltins()
	st := gad.NewSymbolTable(builtins.NameSet)

	cr, err := gad.Compile(st, []byte(script), gad.CompileOptions{})
	if err != nil {
		panic(err)
	}

	ret, err := gad.NewVM(builtins.Build(), cr.Bytecode).RunOpts(&gad.RunOpts{
		Globals: gad.Dict{"multiplier": gad.Int(2)},
		Args:    gad.Args{gad.Array{gad.Int(1), gad.Int(2), gad.Int(3), gad.Int(4)}},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(ret) // [2, 4, 6, 8]
}
```

The flow is:

1. **Builtins** — `gad.NewBuiltins()` creates the builtin set; `.NameSet` seeds
   the symbol table and `.Build()` produces the runtime objects.
2. **Symbol table** — `gad.NewSymbolTable(builtins.NameSet)` tracks declared
   names at compile time.
3. **Compile** — `gad.Compile(st, src, opts)` returns a `*gad.CompileResult`;
   its `.Bytecode` field holds the compiled bytecode.
4. **Run** — `gad.NewVM(builtins.Build(), cr.Bytecode).RunOpts(&gad.RunOpts{…})` executes
   it and returns the script's `return` value as a `gad.Object`.

## Passing Globals and Arguments

* `Globals` is any map-like `gad.Object` (e.g. `gad.Dict`). Script `global`
  declarations read and write through it, so it is also how the script returns
  data back to Go by mutation.
* `Args` provides the positional/variadic values consumed by the script's
  `param` statement.

```go
RunOpts{
    Globals: gad.Dict{"multiplier": gad.Int(2)},
    Args:    gad.Args{gad.Array{gad.Int(1), gad.Int(2)}},
}
```

## Exposing Go Functions

A Go function exposed as a `*gad.Function` becomes callable from a script.
Returning a `gad.Array` lets the script destructure multiple values:

```go
globals := gad.Dict{
    "goAdd": &gad.Function{
        FuncName: "goAdd",
        Value: func(c gad.Call) (gad.Object, error) {
            a := c.Args.Get(0).(gad.Int)
            b := c.Args.Get(1).(gad.Int)
            return a + b, nil
        },
    },
}
// script: global goAdd; return goAdd(2, 3)
```

For wrapping existing Go functions with less boilerplate, the repository
provides the `cmd/mkcallable` code generator.

## Memory and the VM stack: aliasing hazards

> **Critical.** A function/method receives its arguments in `Call.Args`, and the
> argument groups can be **backed by the VM's evaluation stack** — the same
> memory the VM reuses for later operations once your call returns. The same is
> true for the array a compound operator (`arr ++= a, b, c`) hands to a
> `SelfAssignOp…` / `BinOp…` handler. Getting this wrong does not merely produce
> a wrong value: it can **silently corrupt unrelated data** as the VM overwrites
> those stack slots, and the corruption surfaces far from its cause.

Treat everything you receive from the VM as **borrowed and read-only** unless the
API explicitly hands you ownership. Concretely:

- **Never mutate arguments in place.** Do not assign to `call.Args[i][j]`, do not
  `sort`/reverse an argument group, and do not do
  `args := call.Args[i]; args[j] = …`. Reading (`call.Args.Get(i)`,
  `GetOnly(i)`, ranging over the values) is always safe.
- **Never retain a borrowed slice.** If you keep an argument (or a sub-slice of
  one) beyond the call — storing it in a field, a global, a closure, or
  returning it as your result — **copy it first**. A retained stack-backed slice
  becomes garbage the moment the VM reuses those slots.
- **`Args.Values()` may alias.** As an allocation optimization it returns the
  single argument group *directly* (no copy) when there is exactly one; the
  result aliases the caller's data (possibly the stack). Use it only to read.
  When you must mutate or retain the flattened values, use
  **`Args.CopyValues()`** (or `Args.Copy()` for the groups), which always
  allocate.

```go
// WRONG — mutates a borrowed (possibly stack-backed) argument, corrupting the VM.
Value: func(c gad.Call) (gad.Object, error) {
    a := c.Args.Get(0).(gad.Array)
    a[0] = gad.Int(0)         // ← in-place mutation of borrowed memory
    return a, nil             // ← and returns/retains the borrowed slice
},

// RIGHT — read borrowed data; allocate anything you keep or change.
Value: func(c gad.Call) (gad.Object, error) {
    src := c.Args.Get(0).(gad.Array)
    out := make(gad.Array, len(src))
    copy(out, src)            // own copy
    out[0] = gad.Int(0)       // safe: mutate the copy
    return out, nil
},

// RIGHT — retaining the flattened values: copy, don't alias.
Value: func(c gad.Call) (gad.Object, error) {
    return c.Args.CopyValues(), nil   // not c.Args.Values() (may alias)
},
```

The built-in object types follow this rule: for example the binary/append
operators (`arr + x`, `arr ++ it`) always build a **fresh** array (they slice
with a capped length so `append` reallocates) rather than growing a borrowed
backing array, and the `array(…)` constructor returns `Args.CopyValues()`. When
you add your own types or Go functions, do the same.

## Typed Methods with `AddMethod`

A plain `*gad.Function` has one body that must type-check its own arguments. To
give a callable **several typed overloads** that the VM dispatches on by argument
type — and to surface their signatures in `repr(f; indent)` and generated docs —
build each overload with `gad.NewFunction(...)` plus `gad.FunctionWithParams` /
`gad.FunctionWithNamedParams`, then attach them with `gad.AddMethod`.

**Convention:** prefer `AddMethod` (over a single hand-rolled type switch)
whenever a builtin function or type accepts more than one argument shape. Each
overload then carries a declared header, dispatch is handled by the VM, and the
signatures show up in tooling.

```go
// A `clamp` builtin with two typed overloads. The VM picks the int or the
// float method based on the argument types; an unmatched call falls through to
// the function's default body (here, an error).
clamp := gad.NewFunction("clamp",
    func(c gad.Call) (gad.Object, error) {
        return nil, gad.NewArgumentTypeError("0", "int|float", c.Args.Get(0).Type().Name())
    })

method := func(t gad.ObjectType, run func(c gad.Call) (gad.Object, error)) *gad.Function {
    return gad.NewFunction("clamp", run,
        gad.FunctionWithParams(func(p func(name string) *gad.ParamBuilder) {
            p("v").Type(t)
            p("lo").Type(t)
            p("hi").Type(t)
        }))
}

gad.AddMethod(clamp,
    method(gad.TInt, func(c gad.Call) (gad.Object, error) {
        v, lo, hi := c.Args.Get(0).(gad.Int), c.Args.Get(1).(gad.Int), c.Args.Get(2).(gad.Int)
        return max(lo, min(v, hi)), nil
    }),
    method(gad.TFloat, func(c gad.Call) (gad.Object, error) {
        v, lo, hi := c.Args.Get(0).(gad.Float), c.Args.Get(1).(gad.Float), c.Args.Get(2).(gad.Float)
        return max(lo, min(v, hi)), nil
    }),
)
// script: global clamp; return [clamp(5, 0, 3), clamp(0.2, 0.0, 1.0)] // [3, 0.2]
```

`AddMethod` works on any method target: a `*gad.Function` (as above), a builtin
object type (`*gad.BuiltinObjType`), or a registered global builtin. For a
**type**, the overloads become typed constructors/methods:

```go
// Add typed single-argument constructors to a builtin type. Each delegates to
// the type's own constructor; the typed `T(v <kind>)` headers then appear in
// repr(T; indent). (`AddMethod` mutates the type in place.)
gad.AddMethod(MyType,
    gad.NewFunction("MyType", myTypeNew,
        gad.FunctionWithParams(func(p func(name string) *gad.ParamBuilder) {
            p("v").Type(gad.TStr)
        })),
    gad.NewFunction("MyType", myTypeNew,
        gad.FunctionWithParams(func(p func(name string) *gad.ParamBuilder) {
            p("v").Type(gad.TInt)
        })),
)
```

For a **global builtin** registered in `gad.BuiltinObjects`, use
`gad.BuiltinObjects.AddMethod(BuiltinX, methods...)` instead of the package-level
`AddMethod` — it reassigns the entry so the methods survive the static-builtins
snapshot. (See `objects_range.go` for the `Range` type and `module_time_ctors.go`
for the time-module constructors, both built this way.)

`gad.AddMethodOverride(true, target, methods...)` replaces an existing overload
with the same parameter types instead of erroring on the duplicate.

## Operators on custom types

A Go type opts into a binary operator by implementing the matching per-operator
interface from the generated `op_api.go` — one interface per operator, named
`ObjectWith{Op}BinOperator` with a method `BinOp{Op}(vm *VM, right Object)`:

```go
// Vec supports `vec + vec` and `vec < vec`.
type Vec struct{ X, Y int }

func (v Vec) BinOpAdd(_ *gad.VM, right gad.Object) (gad.Object, error) {
    o, ok := right.(Vec)
    if !ok {
        return nil, gad.NewOperandTypeError("+", "Vec", right.Type().Name())
    }
    return Vec{v.X + o.X, v.Y + o.Y}, nil
}

func (v Vec) BinOpLess(_ *gad.VM, right gad.Object) (gad.Object, error) {
    o, ok := right.(Vec)
    if !ok {
        return nil, gad.NewOperandTypeError("<", "Vec", right.Type().Name())
    }
    return gad.Bool(v.X*v.X+v.Y*v.Y < o.X*o.X+o.Y*o.Y), nil
}
```

A type implements only the operators it supports; unsupported ones fall back to
an "unsupported operand types" error. The membership operator `a in b` is
special: it is dispatched on the **right** operand via
`ObjectWithInBinOperator.BinOpIn(vm, value)` (the container reports whether
`value` is a member). The array-membership operator `A ain B` ("all in") is
dispatched the same way via `ObjectWithAinBinOperator.BinOpAin(vm, values)`;
without it, `ain` falls back to testing each value with `in`. To run an operator
generically from Go, call `gad.BinaryOp(vm, tok, left, right)`.

The same operators are also overridable from Gad with
`met gad.binOp{Op}(left T, right U)` (see [Operators](samples/14_user_operators.md)).

Unary and self-assign operators follow the same pattern with their own generated
interfaces:

- Unary (`!`, `-`, `+`, `^`, `++`, `--`): `ObjectWith{Op}UnaryOperator` with
  `UnOp{Op}(vm *gad.VM) (gad.Object, error)`. Logical NOT is universal (any value
  falls back to its truthiness), so only override `UnOpNot` for a custom result.
  Dispatch is per-operator `gad.unOp{Op}` / `met gad.unOp{Op}(operand T)`.
- Self-assign (`x op= y`): `ObjectWith{Op}SelfAssignOperator` with
  `SelfAssignOp{Op}(vm *gad.VM, value gad.Object) (gad.Object, error)`. An
  operator a type does not implement falls back to the binary operator (so
  `x op= y` runs as `x = x op y`). Dispatch is per-operator
  `gad.selfAssignOp{Op}` / `met gad.selfAssignOp{Op}(left T, right U)`.

```go
// Array += v appends one value; ++= v extends.
func (o Array) SelfAssignOpAdd(_ *gad.VM, value gad.Object) (gad.Object, error) {
    return append(o, value), nil
}
```

## Builtins of the host and of a VM's context

A builtin is read by the compiled code by its **id**: `OpGetBuiltin` carries a
16-bit number, and the VM reads the object in a slot — no name looked up. A
global is read by its **name** (`OpGetGlobal`: a constant, looked up in the
`Globals` object at each read): dynamic, and a little slower. So the table of
the builtins (name → id) must be the same when a program is compiled and when
it runs — and when its bytecode is encoded and decoded (a module compiled on its
own records the ids of the builtins it reads, and is linked only where they are
the same).

* **`NewBuiltins()`** is the builtins of the process, to add to. It takes no id of
  the process: the ids its `Set`s give follow the process's, the same for the
  same `Set`s — a program compiled with one table runs with another made alike.
  Its first `Set` copies the process's maps (never written).
* **`Set(name, obj)`** — a builtin of the host for every run (a function, a
  constant).
* **`Reserve(name)`** — a builtin of a **VM's context**: its id is in the table
  the program is compiled with, its object given to each VM by
  **`StaticBuiltins.With`** (or `WithNames`). The VMs a run forks (a function
  called by `filter`, `reduce`, `map`) have it too. Until given, it fails telling
  so. Only reserved ids take an object: a native builtin, or another of the host,
  is never replaced.
* **`Build()`** is the copy of the table a VM runs with; `With` is a `Build` with
  the context's objects. Each copies the builtins with methods **deep**: a method
  a program adds (`met ~str(...)`, `met ~time.Time(...)`, a module's type too)
  stays in its VM's copy — another VM's as it was, even run at once. A builtin
  type is told by its id (`==`, `===`, a param of it, `::`), so a copy is the type
  still. VMs may share one `StaticBuiltins`: the first time a VM changes one of
  its builtins — a method added to `str`, to `time.Time`, a static set on
  `gad.Class` (`VM.OwnObject`, `VM.OwnType`) — its root takes a table of its own
  (a `Build` of the shared one: copied deep, its operators' cache its own), and
  the change goes to its copy; the shared table is never changed, other VMs
  reading it at once. A `*Type` with no builtin id of its own (`gad.Class`, the
  type of `iterator`) is copied in that table the first time it is changed
  (`typeof` of an instance then gives the copy; a copy equals its origin). A type
  held outside the VM's builtins (a host's global, reflection's) is never changed
  by a VM — an error, not a copy nobody reads —, and neither is any other object
  of the process (`IsProcessObject`).

```go
table := gad.NewBuiltins()
table.Set("answer", gad.NewFunction("answer", answer)) // the host's, every run
table.Reserve("request")                              // each run's own

res, _ := gad.Compile(gad.NewSymbolTable(table.NameSet), src, gad.CompileOptions{})
static := table.Build() // once

// for each request: its builtins, its VM
builtins, err := static.WithNames(map[string]gad.Object{"request": reqObject})
ret, err := gad.NewVM(builtins, res.Bytecode).Run()
```

`Build` and `With` are as costly as a copy of the builtins (a few hundred
entries and their tables of methods): make one for each context — a request, a
table of formulas —, not one for each expression; a VM itself is larger (its
stack), so reuse it too (below). The examples: `ExampleBuiltins_Set`,
`ExampleBuiltins_Reserve`, `ExampleStaticBuiltins_With`
(`builtins_example_test.go`).

## Sessions: programs one after another sharing their state

A function is compiled against the constants of its program: its instructions
read them by index. A function of one program called by another (a global set by
the first, read by the second; a method added to a builtin by the first) would
read the second's constants — so each program has a **pool of constants**
(`Bytecode.Pool`), and a function called by a program of another pool is an error
(`ErrForeignFunction`), never a wrong constant read.

A **`Session`** compiles and runs programs one after another sharing their state:
one VM (its builtins, and the methods a program adds to them), the variables a
program declares (the next reads them by name), the `Globals`, and **one pool of
constants** — so a program calls the functions of those compiled before it.

```go
s := gad.NewSession(builtins, gad.CompileOptions{}, nil) // builtins: Build/With
s.Exec(ctx, []byte(`total := 10`))
s.Exec(ctx, []byte(`double := func(x) { return x * 2 }; met ~str(x []int) => "list"`))
ret, err := s.Exec(ctx, []byte(`str(double(total)) + " " + str([1])`)) // "20 list"
```

`Compile` and `Run` are apart: the programs may be compiled first and run after,
in their order; a program of another session (or compiled outside one) is never
run by it. A run returns its `return`'s value, else its last expression's. A
session runs one program at a time; two sessions are apart. `Eval` keeps a
session too (compiling and running at once). Examples: `ExampleSession`,
`ExampleSession_Compile` (`session_example_test.go`).

## Reusing a VM

A `VM` is reusable. After a run you can run again; `Clear` releases references
and resets the stack and module cache between unrelated runs.

## Calling gad functions from Go

Use an `Invoker` to call a gad `CompiledFunction` (or any callable) from Go. It
forks a child VM for a compiled function and reuses the caller's globals and I/O:

```go
inv := gad.NewInvoker(vm, fn)
ret, err := inv.Invoke(gad.Args{args}, nil)
```

`Acquire`/`Release` reuse a pooled VM across several calls (about 3× faster than
a fresh VM per call); call `Release` when done.

### Cancellation and timeouts

Bind a context with `WithContext` to abort a long-running or infinite invoked
function. When the context is cancelled (a `context.WithTimeout` deadline or a
`context.WithCancel` cancel) before the call returns, the whole VM tree is
aborted from the root — so the invoked function **and every VM it spawned through
nested invokers** stop — and `Invoke` returns the context's error
(`context.DeadlineExceeded` / `context.Canceled`):

```go
ctx, cancel := context.WithTimeout(context.Background(), time.Second)
defer cancel()

ret, err := gad.NewInvoker(vm, fn).WithContext(ctx).Invoke(gad.Args{args}, nil)
if errors.Is(err, context.DeadlineExceeded) {
    // the function ran past the deadline and was aborted
}
```

Because the abort cascades from the root, a deadline stops nested invocations at
every level. A nil or non-cancellable context (the default) adds no goroutine and
no overhead. The `Caller` path (`inv.Caller(...)`, a reusable `VMCaller`) honours
the context the same way. For running a whole *script* under a deadline,
`Eval.RunScript(ctx, …)` wires the same context-to-abort guard.

## Modules from Go

Modules — native Go modules, source and compiled modules, modules written in
Gad shipped as Go packages (`gad gomodule`), the conventions of their Go code
and their documentation (`gad:doc`) — are in [Go modules](go-modules.md).

## Type unions and interfaces from Go

A Go host can build **types** — type unions and interfaces — and expose them to a
script (through globals, a builtin, or a module member). Once in scope, they work
everywhere a type is expected: parameter and return types, and the `::` cast.

### Type unions

`gad.NewTypeUnion(members…)` builds a union satisfied by a value matching any
member. Members are ObjectTypes (`gad.TInt`, `gad.TStr`, …), interfaces, or other
unions, so unions nest. It is the Go equivalent of the `type <int|uint|…>`
syntax; the builtin `number` (`int|uint|float|decimal`) is one such union.

```go
globals := gad.Dict{
    "number": gad.NewTypeUnion(gad.TInt, gad.TUint, gad.TFloat, gad.TDecimal),
}
```

```gad ignore
global number
addOne := func(v number) <number> => v + 1
addOne(2)        // 3
addOne(2.5)      // 3.5
addOne("x")      // TypeError: invalid type for argument: found str
1 :: number      // 1 (checked cast)
```

### Native interfaces

`gad.Interface` describes a structural contract, but a **builtin** interface can
instead carry a `Native` predicate: a Go function that decides membership
directly. This matches Go-backed behaviour that is not expressed as Gad members —
it is how the builtin `iterable`, `callable`, `lengther` and `index*` interfaces
work.

```go
// `posInt` accepts a positive int.
posInt := &gad.Interface{
    IName: "posInt",
    Native: func(_ *gad.VM, o gad.Object) (bool, error) {
        i, ok := o.(gad.Int)
        return ok && i > 0, nil
    },
}
globals := gad.Dict{"posInt": posInt}
```

```gad ignore
global posInt
f := func(v posInt) => v
f(5)             // 5
f(-1)            // TypeError: invalid type for argument: found int
```

The predicate receives the VM (nil during a VM-less check, e.g. from another
goroutine) and returns `(matches, error)`; keep it side-effect-free. A *structural*
interface — one that requires named fields, properties or methods — is normally
written in Gad source with `interface { … }` rather than assembled in Go, since
its member types are resolved per-VM (see [Interfaces](samples/24_interfaces.md)).

## Parsing metadata from Go

`parser.ParseMetadata(src, base)` parses the entries of a
[metadata block](samples/metadata.md) written without its brackets —
`type=html, label='Title', readonly` —, as an application keeps them in a Go
struct tag or a configuration value. It returns the block as a
`*node.KeyValueArrayLit` (one `*node.KeyValuePairLit` per entry; a flag has no
`Value`), with single quotes delimiting strings as double quotes do. Positions
are offsets into `src` from `base` — the position of its first byte in
whatever holds it; `0` for the text on its own —, errors included.

```go
kva, err := parser.ParseMetadata(`label='Page title', hint="%s is the page"`, 0)
for _, e := range kva.Elements {
    kv := e.(*node.KeyValuePairLit)
    // kv.Key.String() → "label"; kv.Value.(*node.StrLit).Value() → "Page title"
}
```

## Skipping checks of trusted code

A run checks types as it goes. A host whose scripts are known to be correct may
skip some of it on a hot path, by the flags of the run (`RunOpts.Flags`, a
bitmask; none by default):

| Flag | What is not checked |
|---|---|
| `RunFlagSkipReturnTypeCheck` | what a function returns, by the type its header declares (`func(…) <T>`) |
| `RunFlagSkipReceiverTypeCheck` | the `this` of a method or a property of a class or a mixin |
| `RunFlagSkipTypedArrayItemCheck` | the items written in a typed array |

```go
ret, err := vm.RunOpts(&gad.RunOpts{Flags: gad.RunFlagSkipReturnTypeCheck})
```

## Safety

When writing Go functions, methods or object types, mind the
[aliasing hazards](#memory-and-the-vm-stack-aliasing-hazards): arguments and
operator operands may be backed by the VM stack, so mutating or retaining them
without copying can corrupt unrelated data.

To run untrusted scripts, disable risky builtins/modules before compilation
(the CLI's `-safe` and `-disabled-modules` flags do this) and run inside
whatever sandbox your application provides. Compilation is deterministic, and bytecode
can be serialized for transport and executed later.

To bound execution time — the main defense against infinite loops and runaway
scripts — run under a cancellable context: `Eval.RunScript(ctx, …)` for a whole
script, or `Invoker.WithContext(ctx)` for a single call (see
[Calling gad functions from Go](#calling-gad-functions-from-go)). A cancelled
context aborts the VM tree at the next instruction.

To bound memory, give the run a quota of allocation (see
[Bounding memory](#bounding-memory-the-quota-of-allocation)).

## Bounding memory: the quota of allocation

A deadline stops a script that runs too long, but not one that allocates
too much: `[0 for i in 0..1e9]` or `strings.repeat("x", 1e10)` can exhaust
the process before the deadline comes. Go measures the memory of the whole
process only, so gad counts, per run, the bytes the script allocates, and
aborts the run once its quota is spent.

### Setting a quota

```go
ret, err := vm.RunOpts(&gad.RunOpts{MaxAlloc: 32 << 20}) // 32 MiB
switch {
case err == gad.ErrAllocLimit:
	// the quota was spent: the run was aborted
case err != nil:
	// another error of the script
}
```

- `RunOpts.MaxAlloc` is the bytes the run may allocate, **all of them**: what
  the garbage collector already freed counts too. It bounds the work of
  allocation, not the memory alive at a time. `0` (the default) is no quota.
- The quota is of the **whole tree of VMs** of the run: a function called from
  Go, a method of a class, a callback a builtin calls (`map`, `filter`…) all
  charge the quota of the root.
- Each run of the root starts it again: a VM whose quota was spent runs again
  with a fresh one. A run inside a run (a Go function calling back into the
  VM while it runs) goes on with the quota of the run it is in.
- Spent, the run answers `ErrAllocLimit`, whatever error the abort met on its
  way (a builtin's call wraps it, the run still answers `ErrAllocLimit`).
- `ErrAllocLimit` is **not caught** by the script's `try`/`catch`, as an abort
  is not: a script cannot swallow it and go on.

Combine it with a deadline — `Eval.RunScript(ctx, …)`, `Invoker.WithContext`,
or `time.AfterFunc(d, vm.Kill)` — so that neither the time nor the memory of a
script not trusted is unbounded.

### What is charged

The quota is an estimate: **16 bytes a slot** of an `Object` (an element of an
array, a value of a dict — 32 for a key and its value) and **the length** of a
text or of bytes. It bounds the order of magnitude, not the exact byte.

| Where | Charged |
|---|---|
| an array, a dict, a key-value array written (`[a, b]`, `{k: v}`) | their slots |
| `a + b`, `s += t` on texts or bytes | the whole result (a new text is made, its bytes copied) |
| `a + b` on collections (a new one) | the whole result |
| `a += v`, `a ++= …`, `d += {…}` (changed in place) | what it grew |
| `d[k] = v`, a key new to a dict | the key and its slots |
| a step of an iteration a builtin makes in Go (`collect`, `toArray`, `map`, `filter`, `each`…) | an entry (it may be kept) |
| an array a builtin makes of a known length (`values`…) | its slots, **before** it is made |
| `repeat`, `strings.repeat`, `strings.padLeft`, `strings.padRight` | the result, **before** it is made |

The builtins that make a result by a size charge before they allocate: the
peak never happens. A loop of the script (`for`) is charged by what it makes,
not by its steps.

### Charging from Go

A Go function given to a script allocates outside the VM: it charges the
quota by `VM.Charge` — before it allocates when its arguments say the size,
after when it cannot know it before:

```go
gad.NewFunction("zeros", func(c gad.Call) (gad.Object, error) {
	n, _ := gad.ToGoInt(c.Args.Get(0))
	if !c.VM.Charge(int64(n) * 16) {
		return nil, gad.ErrAllocLimit
	}
	return make(gad.Array, n), nil
})
```

`Charge(n)` reports whether the quota had room for `n` more bytes. When it has
not, the run is aborted, and the function returns `ErrAllocLimit` (or any
error: the run answers `ErrAllocLimit`). Without a quota it always reports
`true`; it is safe from another goroutine. A size beyond what can be counted
is refused, never added.

`VM.Allocated()` is what the run charged so far — after it, in all: an
application that runs many scripts shares one budget among them by giving
each the part left (`MaxAlloc`) and taking back what it did not use.

A Go function that does not charge is not counted: give the scripts not
trusted only the functions that do, or whose results are as small as their
arguments.

### Cost

Without a quota nothing is charged: a field tested at the points that
allocate, never per instruction — the VM's loop is as fast (the `VMFib`
benchmark). With one, an atomic operation per allocation counted.

## See also

For a runnable `embed()` example in Gad, see `samples/embed.gad`.
