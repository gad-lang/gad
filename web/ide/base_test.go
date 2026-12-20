package ide

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// A workspace over a base: the tree has the base's root after its files
// (each file of the base its layer, the ones the workspace overrides
// marked; the workspace's over one, the layer and Base.Mark's); a file of
// the base read only; every write to it refused; a file and a folder of it
// copied to the workspace, none when one is there already.
func TestBase(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.gadx"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	base := layeredFS{MapFS: fstest.MapFS{
		"main.gadx":             {Data: []byte("model")},
		"settings.gad":          {Data: []byte("settings")},
		"common/page.gad":       {Data: []byte("page")},
		"common/print.gad":      {Data: []byte("print")},
		"common/node_modules/x": {Data: []byte("x")},
	}, layers: map[string]string{"main.gadx": "site", "settings.gad": "program",
		"common/page.gad": "program", "common/print.gad": "program"}}
	s, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	s.Base = &Base{FS: base, Name: "Global", Mark: func(name string) string {
		if name == "main.gadx" {
			return "outdated"
		}
		return ""
	}}
	h := s.Handler()
	do := func(method, url, body string) *httptest.ResponseRecorder {
		t.Helper()
		var r *http.Request
		if body == "" {
			r = httptest.NewRequest(method, url, nil)
		} else {
			r = httptest.NewRequest(method, url, strings.NewReader(body))
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	// the workspace: the base told
	var ws struct {
		Base struct{ Path, Name string } `json:"base"`
	}
	_ = json.Unmarshal(do("GET", "/api/ide/workspace", "").Body.Bytes(), &ws)
	if ws.Base.Path != BasePrefix || ws.Base.Name != "Global" {
		t.Errorf("the workspace's base: %+v", ws.Base)
	}

	// the tree
	var tree treeNode
	if err := json.Unmarshal(do("GET", "/api/ide/tree", "").Body.Bytes(), &tree); err != nil {
		t.Fatal(err)
	}
	find := func(n *treeNode, p string) *treeNode {
		var walk func(*treeNode) *treeNode
		walk = func(n *treeNode) *treeNode {
			if n.Path == p {
				return n
			}
			for _, c := range n.Children {
				if f := walk(c); f != nil {
					return f
				}
			}
			return nil
		}
		return walk(n)
	}
	mine := find(&tree, "main.gadx")
	if mine == nil || mine.Overrides != "site" || mine.Mark != "outdated" || mine.ReadOnly {
		t.Errorf("the workspace's main.gadx: %+v", mine)
	}
	b := find(&tree, BasePrefix)
	if b == nil || b.Name != "Global" || !b.ReadOnly || !b.Dir || tree.Children[len(tree.Children)-1] != b {
		t.Fatalf("the base's root, last: %+v", b)
	}
	if n := find(&tree, ":base/main.gadx"); n == nil || !n.Overridden || n.Layer != "site" || !n.ReadOnly {
		t.Errorf("the base's main.gadx: %+v", n)
	}
	if n := find(&tree, ":base/common/page.gad"); n == nil || n.Overridden || n.Layer != "program" {
		t.Errorf("the base's page.gad: %+v", n)
	}
	if find(&tree, ":base/common/node_modules") != nil {
		t.Error("node_modules of the base in the tree")
	}

	// a file of the base: read only
	var f map[string]any
	_ = json.Unmarshal(do("GET", "/api/ide/file?path=:base/common/page.gad", "").Body.Bytes(), &f)
	if f["content"] != "page" || f["readonly"] != true || f["layer"] != "program" || f["path"] != ":base/common/page.gad" {
		t.Errorf("a file of the base: %v", f)
	}
	if w := do("GET", "/api/ide/file?path=:base/../main.gadx", ""); !strings.Contains(w.Body.String(), "mine") {
		t.Errorf("a path out of the base is the workspace's: %s", w.Body)
	}
	if w := do("GET", "/api/ide/file?raw=1&path=:base/settings.gad", ""); w.Body.String() != "settings" {
		t.Errorf("a file of the base, raw: %q", w.Body)
	}

	// no write to the base
	for _, c := range []struct{ method, url, body string }{
		{"PUT", "/api/ide/file", `{"path":":base/x.gad","content":"x"}`},
		{"POST", "/api/ide/mkdir", `{"path":":base/d"}`},
		{"POST", "/api/ide/delete", `{"path":":base/settings.gad"}`},
		{"POST", "/api/ide/rename", `{"path":"main.gadx","to":":base/main.gadx"}`},
		{"POST", "/api/ide/upload", `{"files":[{"path":":base/u.gad","content":"u"}]}`},
		{"POST", "/api/ide/copy", `{"path":":base/settings.gad","to":":base/s2.gad"}`},
	} {
		if w := do(c.method, c.url, c.body); w.Code != http.StatusForbidden {
			t.Errorf("%s %s %s: %d %s", c.method, c.url, c.body, w.Code, w.Body)
		}
	}

	// a copy: a file, at its path
	if w := do("POST", "/api/ide/copy", `{"path":":base/settings.gad"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"settings.gad"`) {
		t.Fatalf("the copy of a file: %d %s", w.Code, w.Body)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "settings.gad")); string(data) != "settings" {
		t.Errorf("the copy: %q", data)
	}
	// a folder: each of its files (not node_modules)
	if w := do("POST", "/api/ide/copy", `{"path":":base/common"}`); w.Code != http.StatusOK {
		t.Fatalf("the copy of a folder: %d %s", w.Code, w.Body)
	}
	for _, p := range []string{"common/page.gad", "common/print.gad"} {
		if _, err := os.Stat(filepath.Join(root, p)); err != nil {
			t.Errorf("not copied: %s", p)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "common/node_modules")); err == nil {
		t.Error("node_modules copied")
	}
	// one there already: 409, the paths told, nothing written
	if err := os.Remove(filepath.Join(root, "common/print.gad")); err != nil {
		t.Fatal(err)
	}
	w := do("POST", "/api/ide/copy", `{"path":":base/common"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "common/page.gad") {
		t.Errorf("a copy over a file: %d %s", w.Code, w.Body)
	}
	if _, err := os.Stat(filepath.Join(root, "common/print.gad")); err == nil {
		t.Error("a copy refused wrote a file")
	}
	// to another path; out of the base, refused
	if w := do("POST", "/api/ide/copy", `{"path":":base/common/print.gad","to":"other/print.gad"}`); w.Code != http.StatusOK {
		t.Errorf("a copy to another path: %d %s", w.Code, w.Body)
	}
	if w := do("POST", "/api/ide/copy", `{"path":"main.gadx"}`); w.Code != http.StatusBadRequest {
		t.Errorf("a copy of the workspace's: %d %s", w.Code, w.Body)
	}
	if w := do("POST", "/api/ide/copy", `{"path":":base/common/print.gad","to":"../out.gad"}`); w.Code != http.StatusOK {
		t.Errorf("a copy to ..: %d %s", w.Code, w.Body)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(root), "out.gad")); err == nil {
		t.Error("a copy out of the workspace")
	}

	// the targets a host asks of a copy
	targets, _, err := s.CopyTargets(":base/common", "lib")
	if err != nil || strings.Join(targets, ",") != "lib/page.gad,lib/print.gad" {
		t.Errorf("CopyTargets: %v %v", targets, err)
	}
}

// baseName: the base's paths only (":base", ":base/x"), never one of the
// workspace that starts like it (":basex") nor one out of it.
func TestBaseName(t *testing.T) {
	for p, want := range map[string]string{
		":base": ".", "/:base": ".", ":base/": ".", ":base/a/b.gad": "a/b.gad", `:base\a`: "a",
		":base/../a": "", ":basex/a": "", "a/:base": "", "": "",
	} {
		got, ok := baseName(p)
		if want == "" {
			if ok {
				t.Errorf("baseName(%q) = %q, not of the base", p, got)
			}
			continue
		}
		if !ok || got != want {
			t.Errorf("baseName(%q) = %q %v, want %q", p, got, ok, want)
		}
	}
}
