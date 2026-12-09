package gadx

import (
	"strings"
	"testing"

	gad "github.com/gad-lang/gad"
)

// An expression that is no gad — incomplete, unbalanced, with more after it
// — is a parse error, never text dropped nor a name: in a tag's text, in an
// HTML region, in a `~` line, in a directive's condition. The error is at
// its line and column in the .gadx (the source positions kept), its tokens
// as the template writes them ('}', not gad's MIXED… names).
func TestInvalidExpressionIsAnError(t *testing.T) {
	for _, c := range []struct{ src, msg, at string }{
		{"@main\n    p {= 1 + }", "expected operand, found '}'", "module.gadx:2:"},
		{"@main\n    p {1 + }", "expected operand, found '}'", "module.gadx:2:"},
		{"@main\n    p {= (1 }", "expected ')', found '}'", "module.gadx:2:"},
		{"@main\n    p {= 1 2 }", "expected '}', found 2", "module.gadx:2:11"},
		{"<p>{1 + }</p>", "expected operand", "module.gadx:1:"},
		{"<div>\n  <p>{= x( }</p>\n</div>", "expected", "module.gadx:2:"},
		{"~ x := 1 +\n<p/>", "expected operand", "module.gadx:1:"},
		{"@if 1 +\n    p a", "expected operand", "module.gadx:1:"},
	} {
		_, _, err := Compile(gad.NewSymbolTable(AppendBuiltins(gad.NewBuiltins()).NameSet), []byte(c.src), gad.CompileOptions{})
		if err == nil {
			t.Errorf("%q: compiled", c.src)
			continue
		}
		msg := err.Error()
		if !strings.Contains(msg, "Parse Error") || !strings.Contains(msg, c.msg) || !strings.Contains(msg, c.at) ||
			strings.Contains(msg, "MIXED") {
			t.Errorf("%q: %v", c.src, msg)
		}
	}
}
