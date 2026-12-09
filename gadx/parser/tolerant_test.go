package parser

import (
	"strings"
	"testing"

	"github.com/gad-lang/gad/parser/source"
)

// ParseFile stops at an expression that is no gad; ParseFileTolerant (the
// tools of an editor) goes on: the statements before and after it read, the
// error beside them, at its line.
func TestParseFileTolerant(t *testing.T) {
	src := "~ a := 1\np {= 1 + }\n~ b := 2\n"
	parse := func(tolerant bool) (int, error) {
		fs := source.NewFileSet()
		p := NewParser(fs.AddFileData("t.gadx", -1, []byte(src)))
		var n int
		var err error
		if tolerant {
			f, e := p.ParseFileTolerant()
			if f != nil {
				n = len(f.Stmts)
			}
			err = e
		} else {
			f, e := p.ParseFile()
			if f != nil {
				n = len(f.Stmts)
			}
			err = e
		}
		return n, err
	}
	if n, err := parse(false); err == nil || n != 0 {
		t.Errorf("ParseFile: %d statements, %v", n, err)
	}
	n, err := parse(true)
	if err == nil || !strings.Contains(err.Error(), "t.gadx:2:") || n != 3 {
		t.Errorf("ParseFileTolerant: %d statements, %v", n, err)
	}
}
