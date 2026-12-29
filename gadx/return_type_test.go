package gadx

import (
	"strings"
	"testing"

	"github.com/gad-lang/gad"
	gnode "github.com/gad-lang/gad/parser/node"
	"github.com/gad-lang/gad/parser/source"
	"github.com/stretchr/testify/require"
)

// Return types checked, `<T?>`, several values and `x? T` in the signature of a
// directive (gad-lang/gad#34), each token at its place in the .gadx.

// A directive returns the markup it builds, whatever type it declares: a
// ReturnFragment, never refused — a value is.
func TestElementsReturnFragment(t *testing.T) {
	var _ gad.ReturnFragment = (*Elements)(nil)

	f := &gad.CompiledFunction{ReturnVars: gad.ReturnVars{{TypesSymbols: gad.ParamType{
		{Name: "int", Index: int(gad.BuiltinInt), Scope: gad.ScopeBuiltin}}}}}
	res, err := gad.Compile(gad.NewSymbolTable(gad.NewBuiltins().NameSet), []byte("return 1"), gad.CompileOptions{})
	require.NoError(t, err)
	vm := gad.NewVM(gad.NewBuiltins().Build(), res.Bytecode)
	_, err = vm.Run()
	require.NoError(t, err)
	require.NoError(t, f.ValidateReturn(vm, &Elements{}))
	require.NoError(t, f.ValidateReturn(vm, gad.Int(1)))
	require.ErrorIs(t, f.ValidateReturn(vm, gad.Str("x")), gad.ErrIncompatibleAssign)
}

func TestReturnTypeRender(t *testing.T) {
	for name, c := range map[string]struct{ src, want string }{
		"markup, whatever is declared": {"@func n(xs array) <int>\n    | {= len(xs)}\n@main\n    +n([1, 2])\n", "2"},
		"markup, several declared":     {"@func n(a) <x? int, y str>\n    | {= a}\n@main\n    +n(3)\n", "3"},
		"comp":                         {"@comp c(a? str) <str?>\n    p {= a ?? \"-\"}\n@main\n    +c(nil)\n    +c(\"x\")\n", "<p>-</p><p>x</p>"},
		"a value by code":              {"@func n(a? int) <int?>\n    ~ return a\n@main\n    p {= n(nil) ?? \"nil\"} {= n(2)}\n", "<p>nil 2</p>"},
		"several values by code":       {"@func n(a) <x? int, y str>\n    ~ return nil, a\n@main\n    ~ x, y := n(\"b\")\n    p {= x ?? \"nil\"} {= y}\n", "<p>nil b</p>"},
		"nullable named, by a comma":   {"@comp c(a str, b? int = 1)\n    p {= a}{= b ?? \"nil\"}\n@main\n    +c(\"x\")\n    +c(\"y\"; b=nil)\n", "<p>x1</p><p>ynil</p>"},
		"no params, a return":          {"@func n() <int?>\n    ~ return nil\n@main\n    p {= n() ?? \"nil\"}\n", "<p>nil</p>"},
		"a name that is no identifier": {"@comp a-b(v? int)\n    p {= v ?? \"nil\"}\n@main\n    +a-b(nil)\n", "<p>nil</p>"},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, c.want, strings.TrimSpace(renderGadx(t, c.src, nil)))
		})
	}
}

// Each ident and type of a signature is at its own offset in the source: the
// marks are the text there.
func TestNullableSignaturePositions(t *testing.T) {
	for _, src := range []string{
		"@func load(id? int|str, *rest? float; opt? bool = yes) <tb? array, p dict>\n    | x\n",
		// not at the start of the file, after multibyte text, on several lines
		"@comp x\n    p ação\n\n@func load(id? int|str,\n    *rest? float\n    ; opt? bool = yes\n) <tb? array, p dict>\n    | x\n",
	} {
		f, decl := parseFuncDecl(t, src)
		at := func(p source.Pos, want string) {
			t.Helper()
			off := source.MustFilePosition(f, p).Offset
			require.True(t, strings.HasPrefix(src[off:], want), "%q at %d: %q", want, off, src[off:])
		}
		check := func(ti *gnode.TypedIdentExpr, name string, types ...string) {
			t.Helper()
			require.Equal(t, name, ti.Ident.Name)
			at(ti.Ident.Pos(), name)
			require.Len(t, ti.Type, len(types))
			for i, typ := range types {
				at(ti.Type[i].Pos(), typ)
			}
		}
		require.Len(t, decl.Params.Args.Values, 1)
		id, rest := decl.Params.Args.Values[0], decl.Params.Args.Var
		check(id, "id", "int", "str")
		check(rest, "rest", "float")
		check(decl.Params.NamedArgs.Names[0], "opt", "bool")
		at(decl.Params.NamedArgs.Values[0].Pos(), "yes")
		require.Len(t, decl.Return, 2)
		check(decl.Return[0], "tb", "array")
		check(decl.Return[1], "p", "dict")
		require.True(t, id.Nullable && rest.Nullable && decl.Params.NamedArgs.Names[0].Nullable)
		require.True(t, decl.Return[0].Nullable)
		require.False(t, decl.Return[1].Nullable)
	}

	src := "@func f() <int|str?>\n    | x\n"
	f, decl := parseFuncDecl(t, src)
	require.True(t, decl.Return[0].Nullable)
	require.Equal(t, strings.Index(src, "int"), source.MustFilePosition(f, decl.Return[0].Type[0].Pos()).Offset)
	require.Equal(t, strings.Index(src, "str"), source.MustFilePosition(f, decl.Return[0].Type[1].Pos()).Offset)
}

// A signature that is no gad is an error at its place, not a signature dropped
// (its params unresolved in the body).
func TestInvalidSignatureIsAnError(t *testing.T) {
	for _, c := range []struct{ src, msg, at string }{
		{"@func n(a int) <tb int?>\n    | {= a}", "goes after its name: `tb? …`", "module.gadx:1:23"},
		{"@main\n    p x\n\n@func n(a int) <int, p str>\n    | {= a}", "names all its values or none", "module.gadx:4:22"},
		{"@comp n(a int) <int?|str>\n    | {= a}", "of a union goes after its last type", "module.gadx:1:21"},
		{"@comp n(\n    a int\n) <x int?>\n    | {= a}", "goes after its name", "module.gadx:3:9"},
		{"@comp n(a int\n    b? = )\n    | {= a}", "expected", "module.gadx:2:"},
	} {
		_, _, err := Compile(gad.NewSymbolTable(AppendBuiltins(gad.NewBuiltins()).NameSet), []byte(c.src), gad.CompileOptions{})
		require.ErrorContains(t, err, "Parse Error", c.src)
		require.ErrorContains(t, err, c.msg, c.src)
		require.ErrorContains(t, err, c.at, c.src)
	}
}

// A value refused is told at the `return` of the .gadx it comes from.
func TestReturnTypeErrorPosition(t *testing.T) {
	for _, c := range []struct {
		src, msg  string
		line, col int
	}{
		{"@func n(a) <int>\n    ~ return a\n@main\n    p a\n    p {= n(\"x\")}\n", "‹str› is not assignable to ‹int›", 2, 7},
		{"@comp other\n    p ação\n\n@func n(\n    a? int\n) <x? int, y str>\n    p a\n    ~ return a, 5\n@main\n    p {= n(1)}\n", "2nd (y): ‹int› is not assignable to ‹str›", 8, 7},
		{"~~\nf := func(a) <int?> {\n    b := a\n    return b\n}\n~~\n@main\n    p {= f(\"x\")}\n", "‹str› is not assignable to ‹int?›", 4, 5},
	} {
		re := runForError(t, c.src)
		require.ErrorContains(t, re, c.msg, c.src)
		line, col := firstTraceLineCol(re)
		require.Equal(t, [2]int{c.line, c.col}, [2]int{line, col}, "%s\n%+v", c.src, re)
	}
	// a function of another type: where the type is asked, by its name
	re := runForError(t, "~~\nRows := <(offset int, limit int) <array>>\nrows := (a) => []\n~~\n@main\n    p ação\n    ~ fn := rows :: Rows\n    p {= fn(1, 2)}\n")
	require.ErrorContains(t, re, "is not assignable to ‹Rows›: it takes 1 parameter, not 2")
	line, _ := firstTraceLineCol(re)
	require.Equal(t, 7, line)
	// a param refused: at the directive's call
	re = runForError(t, "@comp c(v? int)\n    p {= v}\n@main\n    p a\n    +c(\"x\")\n")
	require.ErrorContains(t, re, "expected int?, found str")
	line, _ = firstTraceLineCol(re)
	require.Equal(t, 5, line)
}
