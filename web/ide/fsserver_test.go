package ide

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// layeredFS is a MapFS whose files say their layer.
type layeredFS struct {
	fstest.MapFS
	layers map[string]string
}

func (l layeredFS) LayerOf(name string) string { return l.layers[name] }

// A workspace on an fs.FS: its tree (each file its layer), a file, the
// language's operations; nothing written, run nor out of it.
func TestNewFS(t *testing.T) {
	fsys := layeredFS{MapFS: fstest.MapFS{
		"main.gad":          {Data: []byte("x := 1\n")},
		"lib/comps.gadx":    {Data: []byte("@export comp a\n")},
		".gad/gad.yaml":     {Data: []byte("transpile:\n  writeFunc: w\n")},
		"node_modules/x.js": {Data: []byte("x")},
	}, layers: map[string]string{"main.gad": "publication", "lib/comps.gadx": "library"}}
	h := NewFS(fsys, "snap").Handler()
	do := func(method, url, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, url, strings.NewReader(body)))
		return w
	}

	var ws map[string]any
	_ = json.Unmarshal(do("GET", "/api/ide/workspace", "").Body.Bytes(), &ws)
	if ws["name"] != "snap" || ws["readonly"] != true || ws["git"] != false {
		t.Errorf("workspace: %v", ws)
	}
	if acts, _ := ws["actions"].(map[string]any); acts["edit"] != false || acts["create"] != false {
		t.Errorf("actions: %v", ws["actions"])
	}

	tree := do("GET", "/api/ide/tree", "").Body.String()
	if !strings.Contains(tree, `"path":"lib/comps.gadx","dir":false,"layer":"library"`) ||
		!strings.Contains(tree, `"path":"main.gad","dir":false,"layer":"publication"`) ||
		strings.Contains(tree, "node_modules") || strings.Contains(tree, `"path":".gad`) {
		t.Errorf("tree: %s", tree)
	}
	var f map[string]string
	_ = json.Unmarshal(do("GET", "/api/ide/file?path=lib/comps.gadx", "").Body.Bytes(), &f)
	if f["content"] != "@export comp a\n" || f["layer"] != "library" {
		t.Errorf("file: %v", f)
	}
	if w := do("GET", "/api/ide/file?path=main.gad&raw=1", ""); w.Body.String() != "x := 1\n" {
		t.Errorf("raw: %q", w.Body.String())
	}
	if w := do("GET", "/api/ide/file?path=../../etc/passwd", ""); w.Code == http.StatusOK {
		t.Errorf("out of it: %d", w.Code)
	}
	// the config of FS
	if w := do("POST", "/api/ide/transpile", `{"source":"a"}`); w.Code != http.StatusOK {
		t.Errorf("transpile: %d", w.Code)
	}
	if w := do("POST", "/api/ide/format", `{"source":"x:=1"}`); w.Code != http.StatusOK {
		t.Errorf("format: %d", w.Code)
	}
	// nothing written, run, nor of git
	for _, c := range []struct{ method, url string }{
		{"PUT", "/api/ide/file"}, {"PUT", "/api/ide/config"}, {"POST", "/api/ide/mkdir"}, {"POST", "/api/ide/delete"},
		{"POST", "/api/ide/rename"}, {"POST", "/api/ide/upload"}, {"POST", "/api/ide/fetch"}, {"POST", "/api/ide/run"},
		{"POST", "/api/ide/eval"}, {"POST", "/api/ide/inspect"}, {"POST", "/api/ide/debug/start"}, {"GET", "/api/ide/git/status"},
	} {
		if w := do(c.method, c.url, `{"path":"main.gad","content":"y"}`); w.Code != http.StatusForbidden {
			t.Errorf("%s %s: %d", c.method, c.url, w.Code)
		}
	}
	if string(fsys.MapFS["main.gad"].Data) != "x := 1\n" {
		t.Errorf("written")
	}
}
