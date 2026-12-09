package gadx

import (
	"strings"
	"testing"

	"github.com/gad-lang/gad"
	"github.com/gad-lang/gad/gadx/node"
	"github.com/gad-lang/gad/gadx/parser"
	"github.com/gad-lang/gad/parser/ast"
	gnode "github.com/gad-lang/gad/parser/node"
	"github.com/gad-lang/gad/parser/source"
)

// A `@for` loops over its iterable whole: `x in list ?? []`, `k, v in m ?? {}`
// and `x in c ? a : b` are loops over `list ?? []`, … — not a condition
// `(x in list) ?? []` with x undeclared —; a nil iterable is an empty loop.
func TestForIterableWhole(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"nil", "@main\n    ~ a := nil\n    @for x in a\n        p {= x }\n    p end\n", "<p>end</p>"},
		{"??", "@main\n    ~ a := nil\n    @for x in a ?? [1, 2]\n        p {= x }\n", "<p>1</p><p>2</p>"},
		{"?? given", "@main\n    ~ a := [3]\n    @for x in a ?? [1, 2]\n        p {= x }\n", "<p>3</p>"},
		{"key value ??", "@main\n    ~ a := nil\n    @for k, v in a ?? {k: 1}\n        p {= k + str(v) }\n", "<p>k1</p>"},
		{"ternary", "@main\n    ~ a := nil\n    @for x in a ? a : [4]\n        p {= x }\n", "<p>4</p>"},
		{"c-style", "@main\n    ~ i := 0\n    @for i < 2\n        p {= i }\n        ~ i++\n", "<p>0</p><p>1</p>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := strings.TrimSpace(renderGadx(t, tc.src, nil)); got != tc.want {
				t.Fatalf("render = %q, want %q", got, tc.want)
			}
		})
	}
}

// The parts of an iterable lifted over its `??` keep their places in the
// source, and the header is written back as it was read.
func TestForIterablePositionsAndFormat(t *testing.T) {
	src := "@main\n" +
		"    @for x in t(\"a\") ?? t(\"b\")\n" + // 2
		"        p {= x }\n" +
		"    @for k, v in t(\"c\") ?? t(\"d\")\n" + // 4
		"        p {= k }\n"
	file, err := gad.ParseSource("page.gadx", []byte(src), gad.SourceKindGadx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][2]int{}
	gnode.Walk(file, func(n ast.Node) bool {
		if c, ok := n.(*gnode.CallExpr); ok {
			if id, ok := c.Func.(*gnode.IdentExpr); ok && id.Name == "t" {
				key := c.Args.Values[0].(*gnode.StrLit).Value()
				p := file.InputFile.Set().Position(c.Pos())
				got[key] = [2]int{p.Line, p.Column}
			}
		}
		return true
	})
	for key, want := range map[string][2]int{"a": {2, 15}, "b": {2, 25}, "c": {4, 18}, "d": {4, 28}} {
		if got[key] != want {
			t.Errorf("t(%q) at %v, want %v", key, got[key], want)
		}
	}

	format := func(s string) string {
		f, err := parser.NewParser(source.NewFileSet().AppendFileData("x.gadx", []byte(s))).ParseFile()
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		(&node.File{Stmts: f.Stmts}).WriteGadx(node.NewGadxCodeContext(&b))
		return b.String()
	}
	once := format(src)
	for _, want := range []string{`@for x in t("a") ?? t("b")`, `@for k, v in t("c") ?? t("d")`} {
		if !strings.Contains(once, want) {
			t.Errorf("no %q written back:\n%s", want, once)
		}
	}
	if again := format(once); again != once {
		t.Errorf("not stable:\n%s\n---\n%s", once, again)
	}
}
