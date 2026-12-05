package gadx

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gad-lang/gad"
	"github.com/gad-lang/gad/importers"
)

// rootsTree is a template tree (tpl), a directory of assets (assets: a, a
// sub directory) and one outside both (out: a secret).
func rootsTree(t *testing.T) (tpl, assets, out string) {
	t.Helper()
	tpl, assets, out = t.TempDir(), t.TempDir(), t.TempDir()
	for dir, files := range map[string]map[string]string{
		assets: {"a.txt": "A", "css/print.css": "PRINT", "big.bin": strings.Repeat("x", 64)},
		out:    {"secret.gad": `x := "SECRET"`, "secret.txt": "SECRET"},
	} {
		for name, data := range files {
			p := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	return
}

func renderRoots(t *testing.T, r *Render, dir, src string, globals gad.Dict) (string, error) {
	t.Helper()
	p := filepath.Join(dir, "page.gadx")
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	err := r.Render(&buf, p, globals)
	return buf.String(), err
}

// A template reads only its tree (gad-lang/gad#30): gad.parseFile, an
// absolute import or embed of elsewhere refused — the secret never written
// —; Unsafe, as before.
func TestRenderReadsOnlyItsRoots(t *testing.T) {
	tpl, _, out := rootsTree(t)
	secret := strconv.Quote(filepath.Join(out, "secret.gad"))
	for name, src := range map[string]string{
		"parseFile": "@main\n    p {= len(gad.parseFile(" + secret + ").stmts)}",
		// in a function (a VM forked), in gad.eval (a VM of its own)
		"func":   "~ f := func(x) { return len(gad.parseFile(" + secret + ").stmts) }\n@main\n    p {= str(collect(map([1], f)))}",
		"eval":   "@main\n    p {= gad.eval(" + strconv.Quote("len(gad.parseFile("+secret+").stmts)") + ")}",
		"import": "~ m := import(" + secret + ")\n@main\n    p ok",
		"embed":  "~ e := embed(" + strconv.Quote(filepath.Join(out, "secret.txt")) + ")\n@main\n    p {= str(e.read())}",
	} {
		r := NewRender(tpl)
		got, err := renderRoots(t, r, tpl, src, gad.Dict{})
		// refused by the roots, not by anything else
		if err == nil || strings.Contains(got, "SECRET") || strings.Contains(err.Error(), "SECRET") ||
			!strings.Contains(err.Error(), importers.ErrOutsideRoots.Error()) {
			t.Errorf("%s: not refused by the roots: %q %v", name, got, err)
		}
	}
	r := NewRender(tpl)
	r.Unsafe = true
	got, err := renderRoots(t, r, tpl, "@main\n    p {= len(gad.parseFile("+secret+").stmts)}", gad.Dict{})
	if err != nil || got != "<p>1</p>" {
		t.Errorf("unsafe: %q %v", got, err)
	}
}

// The FileSystem of the globals: a file of its layers, its root as the
// root ("/x", never above it), a sub directory, a layer alone, a listing, a
// glob, a stat; a file larger than MaxRead refused.
func TestFileSystemGlobal(t *testing.T) {
	tpl, assets, _ := rootsTree(t)
	fsys, err := importers.NewFileSystem(importers.Layer{Name: "assets", Dir: assets})
	if err != nil {
		t.Fatal(err)
	}
	files := NewFileSystem(fsys)
	files.MaxRead = 32
	for src, want := range map[string]string{
		`Files.readText("a.txt")`:                 "A",
		`Files.readText("/a.txt")`:                "A",
		`Files.sub("css").readText("print.css")`:  "PRINT",
		`Files.layer("assets").readText("a.txt")`: "A",
		`Files.exists("css/print.css")`:           "true",
		`Files.exists("nope.txt")`:                "false",
		`Files.stat("a.txt").size`:                "1",
		`len(Files.list())`:                       "3",
		`Files.glob("css/*.css")[0]`:              "css/print.css",
		`Files.layers()[0]`:                       "assets",
		`typeName(Files)`:                         "FileSystem",
	} {
		r := NewRender(tpl)
		got, err := renderRoots(t, r, tpl, "@main\n    p {= "+src+"}", gad.Dict{"Files": files})
		if err != nil || got != "<p>"+want+"</p>" {
			t.Errorf("%s: %q %v, want %q", src, got, err, want)
		}
	}
	for _, src := range []string{`Files.readText("../a.txt")`, `Files.sub("css").readText("../a.txt")`, `Files.read("big.bin")`} {
		r := NewRender(tpl)
		if got, err := renderRoots(t, r, tpl, "@main\n    p {= "+src+"}", gad.Dict{"Files": files}); err == nil {
			t.Errorf("%s: not refused: %q", src, got)
		}
	}
}
