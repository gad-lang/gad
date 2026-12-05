package gad_test

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gad-lang/gad"
)

// gad.parseFile reads as the run reads files (RunOpts.ReadFile: its roots,
// gad-lang/gad#30): refused there, nothing read; none given, from disk.
func TestParseFileReadsThroughTheRun(t *testing.T) {
	pth := filepath.Join(t.TempDir(), "secret.gad")
	if err := os.WriteFile(pth, []byte(`x := "SECRET"`), 0o600); err != nil {
		t.Fatal(err)
	}
	builtins := gad.NewBuiltins().Build()
	cr, err := gad.Compile(gad.NewSymbolTable(builtins.Builtins().NameSet),
		[]byte(`f := gad.parseFile(`+strconv.Quote(pth)+`); return len(f.stmts)`), gad.CompileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	refused := errors.New("outside the roots")
	var asked string
	ret, err := gad.NewVM(builtins, cr.BC()).RunOpts(&gad.RunOpts{ReadFile: func(p string) ([]byte, error) {
		asked = p
		return nil, refused
	}})
	if !errors.Is(err, refused) && (err == nil || !strings.Contains(err.Error(), refused.Error())) {
		t.Errorf("refused by the run: %v %v", ret, err)
	}
	if asked != pth {
		t.Errorf("the run asked for %q", asked)
	}
	if ret != nil {
		t.Errorf("read though refused: %v", ret)
	}

	ret, err = gad.NewVM(builtins, cr.BC()).RunOpts(&gad.RunOpts{})
	if err != nil || ret != gad.Int(1) {
		t.Errorf("from disk with no ReadFile: %v %v", ret, err)
	}
}
