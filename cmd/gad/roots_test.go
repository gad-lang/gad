package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gad-lang/gad"
	"github.com/gad-lang/gad/importers"
)

// A script reads its roots alone (gad-lang/gad#30): its directory and
// GADPATH — a module of GADPATH imported —; an absolute path elsewhere,
// "../" above them, gad.parseFile of elsewhere refused; --unsafe-paths, as
// before.
func TestScriptRoots(t *testing.T) {
	dir, lib, out := t.TempDir(), t.TempDir(), t.TempDir()
	write := func(p, s string) {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(lib, "util.gad"), `println("U")`)
	write(filepath.Join(out, "secret.gad"), `println("SECRET")`)
	// a GADPATH entry that is no directory: left out, the others still the
	// roots (never every file instead)
	notDir := filepath.Join(t.TempDir(), "file")
	write(notDir, "x")
	old := sourcePath
	sourcePath = importers.PathList{notDir, lib}
	defer func() { sourcePath, unsafePaths = old, false }()

	run := func(src string) (string, error) {
		var buf bytes.Buffer
		s := newScript(gad.NewBuiltins().Build(), context.Background(), filepath.Join(dir, "main.gad"), dir, []byte(src), nil)
		stdout := os.Stdout
		r, w, _ := os.Pipe()
		os.Stdout = w
		err := s.execute()
		w.Close()
		os.Stdout = stdout
		_, _ = buf.ReadFrom(r)
		return buf.String(), err
	}
	if got, err := run(`import("util")`); err != nil || got != "U\n" {
		t.Fatalf("a module of GADPATH: %q %v", got, err)
	}
	secret := strconv.Quote(filepath.Join(out, "secret.gad"))
	for name, src := range map[string]string{
		"absolute":  `import(` + secret + `)`,
		"above":     `import("../` + filepath.Base(out) + `/secret")`,
		"parseFile": `x := gad.parseFile(` + secret + `)`,
	} {
		got, err := run(src)
		if err == nil || strings.Contains(got, "SECRET") || !strings.Contains(err.Error(), importers.ErrOutsideRoots.Error()) {
			t.Errorf("%s: not refused by the roots: %q %v", name, got, err)
		}
	}
	unsafePaths = true
	if got, err := run(`import(` + secret + `)`); err != nil || got != "SECRET\n" {
		t.Errorf("--unsafe-paths: %q %v", got, err)
	}
}
