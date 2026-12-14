package ide

import (
	"bytes"
	"io/fs"
	"net/http"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// A read-only workspace over an fs.FS (NewFS): its files seen — the tree, a
// file, the config —, the language's operations on a source (format,
// symbols, transpile, doc, diagnose), nothing written nor run: every other
// operation answers 403. The files of a layered FS (Layered) say their
// layer in the tree.

// Layered is an FS whose files are each of a layer ("publication",
// "library"): LayerOf is the layer of the file at name ("" none).
type Layered interface {
	LayerOf(name string) string
}

// NewFS creates a read-only Server on fsys, name the workspace's.
func NewFS(fsys fs.FS, name string) *Server {
	return &Server{FS: fsys, Name: name, dbg: NewDebugManager()}
}

// errReadOnly is the answer to an operation a read-only workspace does not do.
const errReadOnly = "read only"

// fsHandler is the API of a workspace on FS.
func (s *Server) fsHandler() http.Handler {
	mux := http.NewServeMux()
	get := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				writeError(w, http.StatusForbidden, errReadOnly)
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("/api/ide/workspace", s.handleWorkspace)
	mux.HandleFunc("/api/ide/tree", s.handleFSTree)
	mux.HandleFunc("/api/ide/file", get(s.handleFSFile))
	mux.HandleFunc("/api/ide/config", get(s.handleConfig))
	mux.HandleFunc("/api/ide/modules", s.handleModules)
	// the language's, on the source asked: nothing of the files written
	mux.HandleFunc("/api/ide/format", s.handleFormat)
	mux.HandleFunc("/api/ide/symbols", s.handleSymbols)
	mux.HandleFunc("/api/ide/transpile", s.handleTranspile)
	mux.HandleFunc("/api/ide/doc", s.handleDoc)
	mux.HandleFunc("/api/ide/doc-gen", s.handleDocGen)
	mux.HandleFunc("/api/ide/diagnose", s.handleDiagnose)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { writeError(w, http.StatusForbidden, errReadOnly) })
	return withCORS(mux)
}

// fsName is the name in FS of a workspace-relative path ("." the root);
// ok false, one that escapes it.
func fsName(rel string) (string, bool) {
	clean := path.Clean("/" + filepath.ToSlash(rel))
	name := strings.TrimPrefix(clean, "/")
	if name == "" {
		name = "."
	}
	return name, fs.ValidPath(name)
}

// handleFSTree is the tree of the files of FS (handleTree's).
func (s *Server) handleFSTree(w http.ResponseWriter, r *http.Request) {
	root, err := s.buildFSTree(".", r.URL.Query().Get("hidden") == "true")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, root)
}

func (s *Server) buildFSTree(dir string, showHidden bool) (*treeNode, error) {
	entries, err := fs.ReadDir(s.FS, dir)
	if err != nil {
		return nil, err
	}
	node := &treeNode{Name: path.Base(dir), Path: dir, Dir: true}
	if dir == "." {
		node.Name = s.Name
	}
	layered, _ := s.FS.(Layered)
	for _, e := range entries {
		name := e.Name()
		hidden := strings.HasPrefix(name, ".")
		p := path.Join(dir, name)
		if e.IsDir() {
			if alwaysIgnoredDir(name) || (hidden && !showHidden) {
				continue
			}
			child, err := s.buildFSTree(p, showHidden)
			if err != nil {
				return nil, err
			}
			node.Children = append(node.Children, child)
			continue
		}
		if hidden && !showHidden {
			continue
		}
		n := &treeNode{Name: name, Path: p}
		if layered != nil {
			n.Layer = layered.LayerOf(p)
		}
		node.Children = append(node.Children, n)
	}
	sort.Slice(node.Children, func(i, j int) bool {
		a, b := node.Children[i], node.Children[j]
		if a.Dir != b.Dir {
			return a.Dir
		}
		return a.Name < b.Name
	})
	return node, nil
}

// handleFSFile reads a file of FS (GET ?path=; ?raw=1 its bytes as they are).
func (s *Server) handleFSFile(w http.ResponseWriter, r *http.Request) {
	name, ok := fsName(r.URL.Query().Get("path"))
	if !ok || name == "." {
		writeError(w, http.StatusBadRequest, errOutsideRoot.Error())
		return
	}
	data, err := fs.ReadFile(s.FS, name)
	if err != nil {
		writeError(w, statusForFS(err), err.Error())
		return
	}
	if r.URL.Query().Get("raw") != "" {
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeContent(w, r, path.Base(name), time.Time{}, bytes.NewReader(data))
		return
	}
	res := map[string]string{"path": name, "content": string(data)}
	if l, ok := s.FS.(Layered); ok {
		res["layer"] = l.LayerOf(name)
	}
	writeJSON(w, res)
}

// readConfigFile is the config at path (readConfig's): of FS, when the
// workspace is one.
func (s *Server) readConfigFile(p string) (map[string]any, error) {
	if s.FS == nil {
		return readConfig(p)
	}
	name, ok := fsName(p)
	if !ok {
		return map[string]any{}, nil
	}
	data, err := fs.ReadFile(s.FS, name)
	if err != nil {
		return map[string]any{}, nil
	}
	return parseConfig(data)
}
