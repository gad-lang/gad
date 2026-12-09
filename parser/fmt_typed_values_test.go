package parser_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	. "github.com/gad-lang/gad/parser"
	. "github.com/gad-lang/gad/parser/node"
	"github.com/gad-lang/gad/parser/source"
)

// The typed var and const (`var x T = v`, `const k? T|U = v`, a group of
// them) and the contextual new(…) — of a field, a param's default, a named
// param's, nested — are written back as they were read.
func TestFormatTypedValuesReadBack(t *testing.T) {
	for _, src := range []string{
		"var x Page = new(; paper=#a4)",
		"var n? int",
		"const k Paper = #a5",
		// a group as the formatter writes any (the valueless first, on a line)
		"var (y? str, x int = 1, z Page = new(; margins=new(; top=1.0)))",
		"const (a int = 1, b str = \"x\")",
		"var p page.PageSetup = new()",
		"class Book {\n\t*Page\n\t[override]\n\tpaper Paper = #a4\n\tm Margins = new(; top=10.0)\n}",
		"param (; p Page=new(; paper=#a4))",
		"f := func(; m Margins=new(; top=1.0)) => m.top",
		"new := func(x) => x * 2",
	} {
		fs := source.NewFileSet()
		f := fs.AddFileData("fmt", -1, []byte(src))
		file, err := NewParserWithOptions(f, &ParserOptions{Mode: ParseComments}, nil).ParseFile()
		require.NoError(t, err, src)
		out := Code(file.Stmts, CodeWithComments(f, file.Comments), CodeWithPrefix("\t"), CodeWithMinimalParens())
		require.Equal(t, src, out)
		// and read again, the same
		f2 := fs.AddFileData("fmt2", -1, []byte(out))
		file2, err := NewParserWithOptions(f2, &ParserOptions{Mode: ParseComments}, nil).ParseFile()
		require.NoError(t, err, out)
		require.Equal(t, out, Code(file2.Stmts, CodeWithComments(f2, file2.Comments), CodeWithPrefix("\t"), CodeWithMinimalParens()))
	}
}
