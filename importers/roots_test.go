package importers_test

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/gad-lang/gad"
	"github.com/gad-lang/gad/importers"
	"github.com/stretchr/testify/require"
)

// layersFixture is two directories of layers — a, b (a over b) — and one
// outside them (out: a secret), a symbolic link of a to it.
func layersFixture(t *testing.T) (a, b, out string) {
	t.Helper()
	a, b, out = t.TempDir(), t.TempDir(), t.TempDir()
	createFiles(t, a, map[string]string{
		"common.css":       "A",
		"styles/print.css": "A print",
		"comps.gad":        `println("C1")`,
		"data/x.txt":       "x of a",
	})
	createFiles(t, b, map[string]string{
		"common.css": "B",
		"b.css":      "B only",
		"util.gad":   `println("U2")`,
		"data/y.txt": "y of b",
	})
	createFiles(t, out, map[string]string{
		"secret.gad": `println("SECRET")`,
		"secret.txt": "SECRET",
		"evil.yaml":  "includes: ['*']",
	})
	require.NoError(t, os.Symlink(filepath.Join(out, "secret.gad"), filepath.Join(a, "link.gad")))
	require.NoError(t, os.Symlink(filepath.Join(out, "secret.txt"), filepath.Join(a, "link.txt")))
	require.NoError(t, os.Symlink(out, filepath.Join(a, "outdir")))
	return
}

func roots(t *testing.T, dirs ...string) *importers.FileSystem {
	t.Helper()
	var ls []importers.Layer
	for i, d := range dirs {
		ls = append(ls, importers.Layer{Name: fmt.Sprintf("l%d", i), Dir: d})
	}
	f, err := importers.NewFileSystem(ls...)
	require.NoError(t, err)
	t.Cleanup(func() { f.Close() })
	return f
}

// The layers overlaid: a file of the first that has it; a directory of them
// together; a glob of them together; a sub directory its own root (a
// chroot: "/x" its x, nothing above); one layer alone; a path above, or a
// symbolic link out, refused.
func TestFileSystemLayers(t *testing.T) {
	a, b, _ := layersFixture(t)
	f := roots(t, a, b)

	read := func(name string) string {
		data, err := f.ReadFile(name)
		require.NoError(t, err, name)
		return string(data)
	}
	require.Equal(t, "A", read("common.css"))
	require.Equal(t, "A", read("/common.css"))
	require.Equal(t, "B only", read("b.css"))

	ents, err := f.ReadDir("data")
	require.NoError(t, err)
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	require.Equal(t, []string{"x.txt", "y.txt"}, names)

	css, err := f.Glob("*.css")
	require.NoError(t, err)
	sort.Strings(css)
	require.Equal(t, []string{"b.css", "common.css"}, css)

	sub, err := f.SubFileSystem("styles")
	require.NoError(t, err)
	data, err := sub.ReadFile("/print.css")
	require.NoError(t, err)
	require.Equal(t, "A print", string(data))
	_, err = sub.ReadFile("../common.css")
	require.ErrorIs(t, err, fs.ErrInvalid)

	data, err = f.Layer("l1").ReadFile("common.css")
	require.NoError(t, err)
	require.Equal(t, "B", string(data))
	require.Nil(t, f.Layer("nope"))
	require.Equal(t, []string{"l0", "l1"}, f.Layers())

	for _, bad := range []string{"../x", "data/../../x", "a/./b/../../.."} {
		_, err = f.ReadFile(bad)
		require.Error(t, err, bad)
	}
	_, err = f.ReadFile("link.txt")
	require.Error(t, err, "a symbolic link out of the layer")
	_, err = f.ReadFile("outdir/secret.txt")
	require.Error(t, err, "a directory linked out of the layer")

	// an absolute path: of a layer's directory only
	_, err = f.ReadAbs(filepath.Join(a, "common.css"))
	require.NoError(t, err)
	_, err = f.ReadAbs("/etc/hostname")
	require.ErrorIs(t, err, importers.ErrOutsideRoots)
}

// rootsOpts are compiler options whose imports and includes are read from
// the layers (dirs) alone, the main module in the first.
func rootsOpts(t *testing.T, dirs ...string) gad.CompilerOptions {
	opts := gad.DefaultCompilerOptions
	opts.ModuleMap = gad.NewModuleMap().SetExtImporter(&importers.FileImporter{WorkDir: dirs[0], Roots: roots(t, dirs...)})
	return opts
}

// Imports and includes in the roots: a plain name of any layer (as
// GADPATH); an absolute path elsewhere, a "../" above them, a symbolic link
// out of them, a glob out of them — refused, the secret never read.
func TestImportRoots(t *testing.T) {
	a, b, out := layersFixture(t)
	opts := rootsOpts(t, a, b)

	var buf bytes.Buffer
	_, err := run(&buf, []byte(`import("comps"); import("util")`), opts)
	require.NoError(t, err)
	require.Equal(t, "C1\nU2\n", buf.String())

	for name, script := range map[string]string{
		"absolute":         fmt.Sprintf(`return import(%q)`, filepath.Join(out, "secret.gad")),
		"above":            fmt.Sprintf(`return import("../%s/secret")`, filepath.Base(out)),
		"symlink":          `return import("link")`,
		"dir symlink":      `return import("outdir/secret")`,
		"include absolute": fmt.Sprintf(`include (%q); return 1`, filepath.Join(out, "secret.gad")),
		"include above":    fmt.Sprintf(`include ("../%s/secret.gad"); return 1`, filepath.Base(out)),
		"include symlink":  `include ("link.gad"); return 1`,
		"glob outside":     fmt.Sprintf(`return import(%q)`, filepath.Join(out, "*.gad")),
		"glob above":       fmt.Sprintf(`return import("../%s/*.gad")`, filepath.Base(out)),
	} {
		buf.Reset()
		_, err := run(&buf, []byte(script), opts)
		require.Error(t, err, name)
		require.NotContains(t, buf.String(), "SECRET", name)
		require.NotContains(t, err.Error(), "SECRET", name)
	}
	// a glob in a directory linked out: no match (the link not followed),
	// nothing read
	buf.Reset()
	_, err = run(&buf, []byte(`import("outdir/*.gad")`), opts)
	require.NoError(t, err)
	require.NotContains(t, buf.String(), "SECRET")
}

// A relative working directory (the CLI's "modules/"): a "./" name from it
// in the roots.
func TestImportRootsRelativeWorkDir(t *testing.T) {
	a, _, _ := layersFixture(t)
	wd, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(filepath.Dir(a)))
	defer os.Chdir(wd)
	opts := gad.DefaultCompilerOptions
	opts.ModuleMap = gad.NewModuleMap().SetExtImporter(&importers.FileImporter{WorkDir: filepath.Base(a), Roots: roots(t, a)})
	var buf bytes.Buffer
	_, err = run(&buf, []byte(`import("./comps.gad")`), opts)
	require.NoError(t, err)
	require.Equal(t, "C1\n", buf.String())
}

// Embeds in the roots: a file and a directory of the layers (read through
// them, later too); an absolute path elsewhere, a symbolic link out, a
// config file out of them — refused.
func TestEmbedRoots(t *testing.T) {
	a, _, out := layersFixture(t)
	opts := gad.DefaultCompilerOptions
	opts.ModuleMap = gad.NewModuleMap()
	opts.EmbededdMap = gad.NewEmbedMap().SetExtImporter(&importers.EmbeddedFileImporter{Roots: roots(t, a)})

	ret, err := runScript(`return embed("data/x.txt")`, opts)
	require.NoError(t, err)
	data, err := ret.(*gad.Embedded).Read()
	require.NoError(t, err)
	require.Equal(t, "x of a", string(data))

	ret, err = runScript(`e := embed("data"; tree); return str(e)`, opts)
	require.NoError(t, err)
	require.True(t, strings.Contains(string(ret.(gad.Str)), "x.txt"), ret)

	for name, script := range map[string]string{
		"absolute":    fmt.Sprintf(`return embed(%q)`, filepath.Join(out, "secret.txt")),
		"symlink":     `return embed("link.txt")`,
		"dir symlink": `return str(embed("outdir"; tree))`,
		"config":      fmt.Sprintf(`return str(embed("data"; config_file=%q))`, filepath.Join(out, "evil.yaml")),
	} {
		ret, err := runScript(script, opts)
		if err == nil {
			// made, its file never read
			if e, ok := ret.(*gad.Embedded); ok {
				data, rerr := e.Read()
				require.Error(t, rerr, name)
				require.NotContains(t, string(data), "SECRET", name)
				continue
			}
			t.Errorf("%s: not refused: %v", name, ret)
			continue
		}
		require.NotContains(t, err.Error(), "SECRET", name)
	}
}

// Nothing of a directory is held between the reads: a program that made its
// roots, never closed, has no directory open (on Windows, one that is can
// not be removed), and what is read is what is there now.
func TestFileSystemHoldsNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "root")
	createFiles(t, dir, map[string]string{"a.txt": "1", "d/b.txt": "b"})
	f, err := importers.NewFileSystem(importers.Layer{Name: "l", Dir: dir})
	require.NoError(t, err)
	_, err = f.ReadFile("a.txt")
	require.NoError(t, err)
	_, err = f.ReadDir("d")
	require.NoError(t, err)
	file, err := f.Open("d/b.txt")
	require.NoError(t, err)
	data, err := io.ReadAll(file)
	require.NoError(t, err)
	require.Equal(t, "b", string(data))
	require.NoError(t, file.Close())

	if fds, err := os.ReadDir("/proc/self/fd"); err == nil {
		for _, fd := range fds {
			if to, _ := os.Readlink("/proc/self/fd/" + fd.Name()); strings.HasPrefix(to, dir) {
				t.Errorf("held open: %s", to)
			}
		}
	}
	require.NoError(t, os.RemoveAll(dir))
	_, err = f.ReadFile("a.txt")
	require.ErrorIs(t, err, fs.ErrNotExist)
	createFiles(t, dir, map[string]string{"a.txt": "2"})
	data, err = f.ReadFile("a.txt")
	require.NoError(t, err)
	require.Equal(t, "2", string(data))
}
