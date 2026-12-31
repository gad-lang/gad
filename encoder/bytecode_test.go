package encoder_test

import (
	"bytes"
	"context"
	gofmt "fmt"
	"io"
	"os"
	"testing"
	gotime "time"

	"github.com/gad-lang/gad"
	"github.com/stretchr/testify/require"

	"github.com/gad-lang/gad/stdlib/fmt"
	"github.com/gad-lang/gad/stdlib/json"
	"github.com/gad-lang/gad/stdlib/strings"
	"github.com/gad-lang/gad/stdlib/time"
	"github.com/gad-lang/gad/tests"

	. "github.com/gad-lang/gad/encoder"
)

var testObjects = []gad.Object{
	gad.Nil,
	gad.Int(-1), gad.Int(0), gad.Int(1),
	gad.Uint(0), ^gad.Uint(0),
	gad.Char('x'),
	gad.Bool(true), gad.Bool(false),
	gad.Float(0), gad.Float(1.2),
	gad.DecimalZero, gad.DecimalFromFloat(gad.Float(1.2)),
	gad.Str(""), gad.Str("abc"),
	gad.Bytes{}, gad.Bytes("foo"),
	gad.ErrIndexOutOfBounds,
	gad.Dict{"key": gad.Str("xxx")},
	&gad.SyncDict{Value: gad.Dict{"k": gad.Str("")}},
	gad.Array{gad.Nil, gad.True, gad.False},
}

func TestBytecode_file(t *testing.T) {
	temp := t.TempDir()

	bc := &gad.Bytecode{Constants: testObjects,
		Main: compFunc(
			[]byte("test instructions"),
			withLocals(4), withParams("*a"),
			withSourceMap(map[int]int{0: 1, 1: 2}),
		),
	}
	f, err := os.CreateTemp(temp, "mod.gadc")
	require.NoError(t, err)
	defer f.Close()

	var ms ModulesSpec
	ms, err = EncodeBytecodeTo(NewWriteContext(context.Background(), NewWriter(f)), bc)
	require.NoError(t, err)

	_, err = f.Seek(0, io.SeekStart)
	require.NoError(t, err)

	got, err := DecodeBytecodeFrom(NewReadContext(NewReader(f), ReadContextWithModules(ms)))
	require.NoError(t, err)
	testBytecodesEqual(t, bc, got)
}

func TestBytecode_full(t *testing.T) {
	src := `
fmt := import("fmt")
strings := import("strings")
time := import("time")
json := import("json")
srcmod := import("srcmod")

v := int(json.Unmarshal(json.Marshal(1)))
v = int(strings.join([v], ""))
v = srcmod.Incr(v)
v = srcmod.Decr(v)
v = int(fmt.sprintf("%d", v))
return int(v*time.Second/time.Second) // 1 (duration/duration is a float ratio)
`

	opts := gad.DefaultCompilerOptions
	opts.ModuleMap = gad.NewModuleMap().
		AddBuiltinModuleInit("fmt", fmt.ModuleInit).
		AddBuiltinModuleInit("strings", strings.ModuleInit).
		AddBuiltinModuleInit("time", time.ModuleInit).
		AddBuiltinModuleInit("json", json.ModuleInit).
		AddSourceModule("srcmod", []byte(`
export{
	Incr: func(x) { return x + 1 },
	Decr: func(x) { return x - 1 },
}
		`))

	bc, err := Compile([]byte(src), opts)
	require.NoError(t, err)

	wantRet, err := NewVM(bc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, gad.Int(1), wantRet)

	temp := t.TempDir()
	f, err := os.CreateTemp(temp, "program.gadc")
	require.NoError(t, err)
	defer f.Close()

	var (
		buf bytes.Buffer
		ms  = GoModulesFromModulesMap(opts.ModuleMap)
	)

	logmicros(t, "encode time: %d microsecs", func() {
		_, err = EncodeBytecodeTo(NewWriteContext(context.Background(), NewWriter(&buf)), bc)
	})
	require.NoError(t, err)

	t.Logf("written size: %v bytes", buf.Len())

	_, err = buf.WriteTo(f)
	require.NoError(t, err)

	_, err = f.Seek(0, io.SeekStart)
	require.NoError(t, err)

	var gotBc *gad.Bytecode
	logmicros(t, "decode time: %d microsecs", func() {
		gotBc, err = DecodeBytecodeFrom(NewReadContext(NewReader(f), ReadContextWithGoModules(ms)))
	})

	require.NoError(t, err)
	require.NotNil(t, gotBc)

	var gotRet gad.Object
	logmicros(t, "run time: %d microsecs", func() {
		gotRet, err = NewVM(gotBc).Run(nil)
	})
	require.NoError(t, err)

	require.Equal(t, wantRet, gotRet)
}

func testBytecodesEqual(t *testing.T, want, got *gad.Bytecode) {
	t.Helper()
	// the pools of constants: numbers of the process, never encoded
	want.SetPool(0)
	got.SetPool(0)

	require.Equal(t, want.FileSet, got.FileSet)
	require.Equal(t, unpooled(want.Main), unpooled(got.Main))
	require.Equalf(t, unpooledAll(want.Constants), unpooledAll(got.Constants),
		"expected:%s\nactual:%s", tests.Sdump(want.Constants), tests.Sdump(want.Constants))
	testBytecodeConstants(t, NewVM(got).Init(), want.Constants, got.Constants)
	require.Equal(t, want.NumModules, got.NumModules)
}

func logmicros(t *testing.T, format string, f func()) {
	t0 := gotime.Now()
	f()
	t.Logf(format, gotime.Since(t0).Microseconds())
}

var builtins = gad.NewBuiltins().Build()

func NewSymbolTable() *gad.SymbolTable {
	return gad.NewSymbolTable(builtins.Builtins().NameSet)
}

func Compile(script []byte, opts gad.CompilerOptions) (bc *gad.Bytecode, err error) {
	cr1, err := gad.Compile(NewSymbolTable(), []byte(script), gad.CompileOptions{CompilerOptions: opts})
	bc = cr1.BC()
	return
}

func NewVM(bc *gad.Bytecode) *gad.VM {
	return gad.NewVM(builtins, bc).Init()
}

func TestEnumBytecodeRoundtrip(t *testing.T) {
	src := "enum Perm { Read, Write, Exec = 10, All = Read | Write }\n" +
		"return [Perm.Read.value, Perm.Exec.value, Perm.All.value, Perm.Exec.name]"

	bc, err := Compile([]byte(src), gad.CompilerOptions{})
	require.NoError(t, err)
	wantRet, err := NewVM(bc).Run(nil)
	require.NoError(t, err)

	var buf bytes.Buffer
	ms, err := EncodeBytecodeTo(NewWriteContext(context.Background(), NewWriter(&buf)), bc)
	require.NoError(t, err)

	gotBc, err := DecodeBytecodeFrom(NewReadContext(NewReader(bytes.NewReader(buf.Bytes())), ReadContextWithModules(ms)))
	require.NoError(t, err)

	gotRet, err := NewVM(gotBc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, wantRet, gotRet)
}

// An enum made of others, or built where it is declared, is the same after a
// round-trip: its parent the enum of the module, its metadata, and where its
// numbering ends.
func TestEnumParentsBytecodeRoundtrip(t *testing.T) {
	src := "[k=1] enum A { bit a; [label=\"B\"] b }\n" +
		"enum B { *A; c }\n" +
		"f := func(p) { enum D { *p; [m=2] d; **({e: 64}); g = a | d }; return D }\n" +
		"D := f(B)\n" +
		"return [B.@parents[0] == A, D.@parents[0] == B, str(A.@meta), str(B.b.@meta), str(D.b.@meta), str(D.d.@meta), str(D.@pairs)]"
	bc, err := Compile([]byte(src), gad.CompilerOptions{})
	require.NoError(t, err)
	want := gad.Array{gad.True, gad.True, gad.Str("(;k=1)"), gad.Str(`(;label="B")`), gad.Str(`(;label="B")`), gad.Str("(;m=2)"),
		gad.Str("(;a=1u, b=2u, c=4u, d=8u, e=64, g=9u)")}
	got, err := NewVM(bc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, want, got)

	var buf bytes.Buffer
	ms, err := EncodeBytecodeTo(NewWriteContext(context.Background(), NewWriter(&buf)), bc)
	require.NoError(t, err)
	gotBc, err := DecodeBytecodeFrom(NewReadContext(NewReader(bytes.NewReader(buf.Bytes())), ReadContextWithModules(ms)))
	require.NoError(t, err)
	got, err = NewVM(gotBc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, want, got)
}

// Each enum is written once: a chain of enums, each with the two before as its
// parents, does not double at each one.
func TestEnumParentsBytecodeSize(t *testing.T) {
	src := "enum E0 { a }\nenum E1 { *E0; b1 }\n"
	for i := 2; i < 40; i++ {
		src += gofmt.Sprintf("enum E%d { *E%d; *E%d; b%d = %d }\n", i, i-1, i-2, i, i+1)
	}
	bc, err := Compile([]byte(src+"return E39.@parents[0] == E38"), gad.CompilerOptions{})
	require.NoError(t, err)
	var buf bytes.Buffer
	ms, err := EncodeBytecodeTo(NewWriteContext(context.Background(), NewWriter(&buf)), bc)
	require.NoError(t, err)
	require.Less(t, buf.Len(), 200_000)
	gotBc, err := DecodeBytecodeFrom(NewReadContext(NewReader(bytes.NewReader(buf.Bytes())), ReadContextWithModules(ms)))
	require.NoError(t, err)
	got, err := NewVM(gotBc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, gad.True, got)
}

func TestMetaTypeBytecodeRoundtrip(t *testing.T) {
	// A `type<X>` parameter compiles to a MetaType constant carrying X's symbol;
	// it must survive an encode/decode round-trip and still dispatch on the type
	// value after decode.
	src := "class Rect {}\nclass Point {}\n" +
		"func d { (t type<Rect>) => 1; (t type<Point>) => 2 }\n" +
		"return [d(Rect), d(Point)]"

	bc, err := Compile([]byte(src), gad.CompilerOptions{})
	require.NoError(t, err)
	wantRet, err := NewVM(bc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, gad.Array{gad.Int(1), gad.Int(2)}, wantRet)

	var buf bytes.Buffer
	ms, err := EncodeBytecodeTo(NewWriteContext(context.Background(), NewWriter(&buf)), bc)
	require.NoError(t, err)

	gotBc, err := DecodeBytecodeFrom(NewReadContext(NewReader(bytes.NewReader(buf.Bytes())), ReadContextWithModules(ms)))
	require.NoError(t, err)

	gotRet, err := NewVM(gotBc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, wantRet, gotRet)
}

// TestIncludeBytecodeRoundtrip verifies bytecode built from an `include`
// (inlined statements wrapped in OpPushSource/OpPopSource, whose
// source name is a Str constant) survives an encode/decode round-trip: `@file`
// still reports the included source after decode.
func TestIncludeBytecodeRoundtrip(t *testing.T) {
	mm := gad.NewModuleMap()
	mm.AddSourceModule("name.gad", []byte(`x := 40; got := @file`))

	src := `include ("name.gad"); return [x + 2, got]`

	bc, err := Compile([]byte(src), gad.CompilerOptions{ModuleMap: mm})
	require.NoError(t, err)
	wantRet, err := NewVM(bc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, gad.Array{gad.Int(42), gad.Str("name.gad")}, wantRet)

	var buf bytes.Buffer
	ms, err := EncodeBytecodeTo(NewWriteContext(context.Background(), NewWriter(&buf)), bc)
	require.NoError(t, err)

	gotBc, err := DecodeBytecodeFrom(NewReadContext(NewReader(bytes.NewReader(buf.Bytes())), ReadContextWithModules(ms)))
	require.NoError(t, err)

	gotRet, err := NewVM(gotBc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, wantRet, gotRet)
}

// TestFuncMetadataBytecodeRoundtrip verifies a function's `[k=v, …]` metadata
// (CompiledFunction.Meta) survives an encode/decode round-trip: `fn.@meta` still
// reports it after decode.
func TestFuncMetadataBytecodeRoundtrip(t *testing.T) {
	src := "[route=\"/save\", auth]\nfunc save(x) { return x }\nreturn str(save.@meta)"

	bc, err := Compile([]byte(src), gad.CompilerOptions{})
	require.NoError(t, err)
	wantRet, err := NewVM(bc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, gad.Str(`(;route="/save", auth)`), wantRet)

	var buf bytes.Buffer
	ms, err := EncodeBytecodeTo(NewWriteContext(context.Background(), NewWriter(&buf)), bc)
	require.NoError(t, err)

	gotBc, err := DecodeBytecodeFrom(NewReadContext(NewReader(bytes.NewReader(buf.Bytes())), ReadContextWithModules(ms)))
	require.NoError(t, err)

	gotRet, err := NewVM(gotBc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, wantRet, gotRet)
}

// TestInterfaceSliceBytecodeRoundtrip verifies an array interface survives an
// encode/decode round-trip: its depth, leaf element types, `**rest`, metadata and
// field nullability/metadata (all encoded with the interface constant).
func TestInterfaceSliceBytecodeRoundtrip(t *testing.T) {
	src := `
		sat := func(v, T) { try { v :: T; return true } catch { return false } }
		[kind="nums"]
		interface numerics []<int|float>
		interface pts [] { [db=(;pk)]
			x int
			y? int }
		return [sat([1, 2.5], numerics), sat([1, "x"], numerics), sat([{x: 1}], pts),
			sat([{x: "a"}], pts), numerics.@depth, str(numerics.@meta), str(pts.x.@meta)]`

	bc, err := Compile([]byte(src), gad.CompilerOptions{})
	require.NoError(t, err)
	wantRet, err := NewVM(bc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, gad.Array{gad.True, gad.False, gad.True, gad.False, gad.Int(1),
		gad.Str(`(;kind="nums")`), gad.Str(`(;db=(;pk))`)}, wantRet)

	var buf bytes.Buffer
	ms, err := EncodeBytecodeTo(NewWriteContext(context.Background(), NewWriter(&buf)), bc)
	require.NoError(t, err)
	gotBc, err := DecodeBytecodeFrom(NewReadContext(NewReader(bytes.NewReader(buf.Bytes())), ReadContextWithModules(ms)))
	require.NoError(t, err)
	gotRet, err := NewVM(gotBc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, wantRet, gotRet)
}

// TestTypedArrayBytecodeRoundtrip verifies a typed array type declaration (with
// metadata and a member body) runs the same after an encode/decode round-trip.
func TestTypedArrayBytecodeRoundtrip(t *testing.T) {
	src := `
		[unit="m"]
		type nums []int {
			label = "x"
			methods { sum() { s := 0; for v in this { s += v }; return s } }
		}
		n := nums(1, 2, 3)
		return [str(n), n.sum(), str(nums.@meta)]`

	bc, err := Compile([]byte(src), gad.CompilerOptions{})
	require.NoError(t, err)
	wantRet, err := NewVM(bc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, gad.Array{gad.Str(`nums[1, 2, 3]{label: "x"}`), gad.Int(6), gad.Str(`(;unit="m")`)}, wantRet)

	var buf bytes.Buffer
	ms, err := EncodeBytecodeTo(NewWriteContext(context.Background(), NewWriter(&buf)), bc)
	require.NoError(t, err)
	gotBc, err := DecodeBytecodeFrom(NewReadContext(NewReader(bytes.NewReader(buf.Bytes())), ReadContextWithModules(ms)))
	require.NoError(t, err)
	gotRet, err := NewVM(gotBc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, wantRet, gotRet)
}

// TestInterfaceExtendsBytecodeRoundtrip verifies interface parents bound at run
// time (OpInterfaceExtends) — a single parent, a literal list and a variable
// holding one — behave the same after an encode/decode round-trip.
func TestInterfaceExtendsBytecodeRoundtrip(t *testing.T) {
	src := `
		sat := func(v, T) { try { v :: T; return true } catch { return false } }
		interface A { a int }
		interface B { b int }
		ps := [A, B]
		interface I1 { *A }
		interface I2 { *[A, B] }
		interface I3 { *ps; c int }
		return [sat({a: 1}, I1), sat({}, I1), sat({a: 1, b: 2}, I2), sat({a: 1}, I2),
			sat({a: 1, b: 2, c: 3}, I3), sat({a: 1, b: 2}, I3)]`

	bc, err := Compile([]byte(src), gad.CompilerOptions{})
	require.NoError(t, err)
	wantRet, err := NewVM(bc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, gad.Array{gad.True, gad.False, gad.True, gad.False, gad.True, gad.False}, wantRet)

	var buf bytes.Buffer
	ms, err := EncodeBytecodeTo(NewWriteContext(context.Background(), NewWriter(&buf)), bc)
	require.NoError(t, err)
	gotBc, err := DecodeBytecodeFrom(NewReadContext(NewReader(bytes.NewReader(buf.Bytes())), ReadContextWithModules(ms)))
	require.NoError(t, err)
	gotRet, err := NewVM(gotBc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, wantRet, gotRet)
}

// TestStructuralTypesBytecodeRoundtrip verifies the structural type constants a
// type position compiles to — an array type (`[]int`) and a pointer type
// (`*int`, `*<int|str>`) — survive an encode/decode round-trip, and that `&` and
// `.v` (the pointer opcodes) run the same afterwards.
func TestStructuralTypesBytecodeRoundtrip(t *testing.T) {
	src := `
		sat := func(f) { try { f(); return true } catch { return false } }
		count := func(xs []int) => len(xs)
		bump := func(p *int) { p.v += 1 }
		kind := func(v *<int|str>) => typeName(v.v)
		n := 1
		bump(&n)
		s := "a"
		return [count([1, 2]), n, kind(&s), sat(() => count(["x"])), sat(() => bump(&s))]`

	bc, err := Compile([]byte(src), gad.CompilerOptions{})
	require.NoError(t, err)
	wantRet, err := NewVM(bc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, gad.Array{gad.Int(2), gad.Int(2), gad.Str("str"), gad.False, gad.False}, wantRet)

	var buf bytes.Buffer
	ms, err := EncodeBytecodeTo(NewWriteContext(context.Background(), NewWriter(&buf)), bc)
	require.NoError(t, err)
	gotBc, err := DecodeBytecodeFrom(NewReadContext(NewReader(bytes.NewReader(buf.Bytes())), ReadContextWithModules(ms)))
	require.NoError(t, err)
	gotRet, err := NewVM(gotBc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, wantRet, gotRet)
}

// A function header, as a type written in place or by its name, a method
// interface and an interface of them: the types they name — a local one too —
// after the round trip.
func TestFuncTypeBytecodeRoundtrip(t *testing.T) {
	src := `
		interface Table { columns array, rows <(offset int, limit int) <array>> }
		TableFunc := <() <Table>>
		meti Named { () <Table> }
		sat := func(f) { try { f(); return true } catch { return false } }
		page := func(source <() <Table>>) => source().rows(1, 2)
		table := () <Table> => ({columns: [], rows: (a, b) => [a, b]})
		wrong := () <str> => ""
		return [page(table :: TableFunc), sat(() => page(wrong)), sat(() => wrong :: TableFunc),
			sat(() => wrong :: Named), sat(() => table :: Named)]`

	bc, err := Compile([]byte(src), gad.CompilerOptions{})
	require.NoError(t, err)
	wantRet, err := NewVM(bc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, gad.Array{gad.Array{gad.Int(1), gad.Int(2)}, gad.False, gad.False, gad.False, gad.True}, wantRet)

	var buf bytes.Buffer
	ms, err := EncodeBytecodeTo(NewWriteContext(context.Background(), NewWriter(&buf)), bc)
	require.NoError(t, err)
	gotBc, err := DecodeBytecodeFrom(NewReadContext(NewReader(bytes.NewReader(buf.Bytes())), ReadContextWithModules(ms)))
	require.NoError(t, err)
	gotRet, err := NewVM(gotBc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, wantRet, gotRet)
}

// A UUID constant (`uuid("…")`, compiled to one) is encoded and decoded with
// the bytecode: its 16 bytes, the same UUID.
func TestUUIDConstantBytecodeRoundtrip(t *testing.T) {
	src := `a := uuid("01a0a168-6707-748f-b487-c0ab78e25c11"); return [a, a.version, uuid("{01a0a168-6707-748f-b487-c0ab78e25c11}") == a]`

	bc, err := Compile([]byte(src), gad.CompilerOptions{})
	require.NoError(t, err)
	var found bool
	for _, c := range bc.Constants {
		if _, ok := c.(gad.UUID); ok {
			found = true
		}
	}
	require.True(t, found, "no UUID constant")
	wantRet, err := NewVM(bc).Run(nil)
	require.NoError(t, err)

	var buf bytes.Buffer
	ms, err := EncodeBytecodeTo(NewWriteContext(context.Background(), NewWriter(&buf)), bc)
	require.NoError(t, err)
	gotBc, err := DecodeBytecodeFrom(NewReadContext(NewReader(bytes.NewReader(buf.Bytes())), ReadContextWithModules(ms)))
	require.NoError(t, err)

	gotRet, err := NewVM(gotBc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, wantRet, gotRet)
}
