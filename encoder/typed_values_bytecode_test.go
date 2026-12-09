package encoder_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/gad-lang/gad"
	"github.com/stretchr/testify/require"

	. "github.com/gad-lang/gad/encoder"
)

// The values of a type — the defaults made of their fields' types, the
// contextual new(…) (of its place, nested in another's, of a param's and a
// named param's default), the typed var and const, [override] — run the
// same after an encode/decode round-trip of the bytecode: its builtins
// (:typedValue, :newValue) and its typed symbols survive it.
func TestTypedValuesBytecodeRoundtrip(t *testing.T) {
	src := `
		enum Paper { a4; a5 }
		class Margins { top float = 20.0; inner float = 20.0 }
		class Page {
			paper Paper = "a5"
			margins Margins = new(; top=10.0)
			methods { css() => this.paper.name + " " + str(this.margins.top) }
		}
		class Book { *Page; [override] paper Paper = #a4 }
		class Doc { page Page = new(; paper=#a4, margins=new(; inner=30.0)) }
		param (; p Page = new(; paper=#a4))
		f := func(; m Margins = new(; top=1.0)) => m.top
		var x Page = new()
		x = {paper: "a4"}
		var n int = 1
		n += 2
		n++
		const k Paper = #a5
		refused := ""
		try { n = "s" } catch e { refused = "refused" }
		d := Doc()
		return [typeName(p), p.paper.name, f(), typeName(x), x.paper.name, n, typeName(k), refused,
			d.page.margins.inner, d.page.margins.top, Book().css()]`

	bc, err := Compile([]byte(src), gad.CompilerOptions{})
	require.NoError(t, err)
	wantRet, err := NewVM(bc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, gad.Array{gad.Str("Page"), gad.Str("a4"), gad.Float(1), gad.Str("Page"), gad.Str("a4"),
		gad.Int(4), gad.Str("Paper"), gad.Str("refused"), gad.Float(30), gad.Float(20), gad.Str("a4 10")}, wantRet)

	var buf bytes.Buffer
	ms, err := EncodeBytecodeTo(NewWriteContext(context.Background(), NewWriter(&buf)), bc)
	require.NoError(t, err)
	gotBc, err := DecodeBytecodeFrom(NewReadContext(NewReader(bytes.NewReader(buf.Bytes())), ReadContextWithModules(ms)))
	require.NoError(t, err)
	gotRet, err := NewVM(gotBc).Run(nil)
	require.NoError(t, err)
	require.Equal(t, wantRet, gotRet)
}
