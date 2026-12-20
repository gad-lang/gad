package ide

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// A base of a workspace (Server.Base): files beneath it, read only — what
// the workspace's own override at the same path (a layered program: the
// templates of a publication over its model's and its library's) —, seen
// in the tree as a root of their own, under BasePrefix. Nothing of it is
// written: a file of it is copied to the workspace (POST /api/ide/copy) and
// changed there; the copy deleted, the base's counts again.

// BasePrefix is the root of the base's files in the paths of the IDE
// (":base/common/page.gad"); never a path of the workspace's.
const BasePrefix = ":base"

// Base is a read-only layer beneath the workspace.
type Base struct {
	// FS are its files; a Layered one says the layer of each.
	FS fs.FS
	// Name is its root's name in the tree ("Global").
	Name string
	// CopyLabel, when set, is the name of the action that copies a file of
	// it to the workspace ("Copy to the publication"); the IDE's own
	// otherwise.
	CopyLabel string
	// Mark, when set, is a mark of a file of the workspace that overrides
	// the base's at name ("outdated": its original changed since it was
	// copied; "" none), shown beside it.
	Mark func(name string) string
}

// baseName is the name in the base of a path of the IDE: ok, one under
// BasePrefix ("." its root).
func baseName(p string) (string, bool) {
	clean := path.Clean("/" + strings.ReplaceAll(p, `\`, "/"))
	rest, ok := strings.CutPrefix(clean, "/"+BasePrefix)
	if !ok || (rest != "" && rest[0] != '/') {
		return "", false
	}
	name := strings.TrimPrefix(rest, "/")
	if name == "" {
		return ".", true
	}
	return name, fs.ValidPath(name)
}

// InBase says whether the path p of the IDE is of the base (BasePrefix).
func InBase(p string) bool {
	_, ok := baseName(p)
	return ok
}

// baseRequest is what a write says of its paths: one of them in the base,
// it is refused.
type baseRequest struct {
	Path  string `json:"path"`
	To    string `json:"to"`
	Files []struct {
		Path string `json:"path"`
	} `json:"files"`
}

// withBase serves the base of s over next (the workspace's API): the tree
// with the base's root, its files read, every write to it refused, the
// copies to the workspace.
func (s *Server) withBase(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ide/tree":
			s.handleBaseTree(w, r)
			return
		case "/api/ide/copy":
			s.handleCopy(w, r)
			return
		case "/api/ide/workspace":
			s.handleBaseWorkspace(w, r)
			return
		case "/api/ide/file":
			if r.Method == http.MethodGet {
				if name, ok := baseName(r.URL.Query().Get("path")); ok {
					s.handleBaseFile(w, r, name)
					return
				}
			}
		}
		if r.Method != http.MethodGet && r.Method != http.MethodOptions && r.Body != nil &&
			!strings.HasPrefix(r.URL.Path, "/api/ide/git/") {
			body, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			var b baseRequest
			_ = json.Unmarshal(body, &b)
			paths := []string{b.Path, b.To}
			for _, f := range b.Files {
				paths = append(paths, f.Path)
			}
			for _, p := range paths {
				if p != "" && InBase(p) {
					writeError(w, http.StatusForbidden, errReadOnly)
					return
				}
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		next.ServeHTTP(w, r)
	})
}

// handleBaseWorkspace is the workspace's, the base told: its root and name.
func (s *Server) handleBaseWorkspace(w http.ResponseWriter, r *http.Request) {
	rec := &bodyRecorder{header: http.Header{}, status: http.StatusOK}
	s.handleWorkspace(rec, r)
	var ws map[string]any
	if err := json.Unmarshal(rec.body.Bytes(), &ws); err != nil || rec.status != http.StatusOK {
		w.WriteHeader(rec.status)
		_, _ = w.Write(rec.body.Bytes())
		return
	}
	ws["base"] = s.Base.Info()
	writeJSON(w, ws)
}

// Info is the base as the workspace tells it (its "base"): its root, its
// name, the name of its copy.
func (b *Base) Info() map[string]string {
	info := map[string]string{"path": BasePrefix, "name": b.Name}
	if b.CopyLabel != "" {
		info["copyLabel"] = b.CopyLabel
	}
	return info
}

// bodyRecorder keeps what a handler writes.
type bodyRecorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *bodyRecorder) Header() http.Header         { return b.header }
func (b *bodyRecorder) Write(p []byte) (int, error) { return b.body.Write(p) }
func (b *bodyRecorder) WriteHeader(status int)      { b.status = status }

// handleBaseTree is the workspace's tree with the base's root after its
// files: each file of the base its layer and whether the workspace has one
// over it; each of the workspace over one of the base, the layer it
// overrides and its mark.
func (s *Server) handleBaseTree(w http.ResponseWriter, r *http.Request) {
	showHidden := r.URL.Query().Get("hidden") == "true"
	root, err := s.buildTree(s.Root, showHidden)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	base, err := s.buildBaseTree(".", showHidden)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if base != nil {
		s.markOverrides(root)
		root.Children = append(root.Children, base)
	}
	writeJSON(w, root)
}

// buildBaseTree is the tree of the base's dir, its paths under BasePrefix.
func (s *Server) buildBaseTree(dir string, showHidden bool) (*treeNode, error) {
	entries, err := fs.ReadDir(s.Base.FS, dir)
	if err != nil {
		return nil, err
	}
	node := &treeNode{Name: path.Base(dir), Path: path.Join(BasePrefix, dir), Dir: true, ReadOnly: true}
	if dir == "." {
		node.Name, node.Path = s.Base.Name, BasePrefix
	}
	layered, _ := s.Base.FS.(Layered)
	for _, e := range entries {
		name := e.Name()
		hidden := strings.HasPrefix(name, ".")
		p := path.Join(dir, name)
		if e.IsDir() {
			if alwaysIgnoredDir(name) || (hidden && !showHidden) {
				continue
			}
			child, err := s.buildBaseTree(p, showHidden)
			if err != nil {
				return nil, err
			}
			node.Children = append(node.Children, child)
			continue
		}
		if hidden && !showHidden {
			continue
		}
		n := &treeNode{Name: name, Path: path.Join(BasePrefix, p), ReadOnly: true}
		if layered != nil {
			n.Layer = layered.LayerOf(p)
		}
		if _, err := os.Stat(filepath.Join(s.Root, filepath.FromSlash(p))); err == nil {
			n.Overridden = true
		}
		node.Children = append(node.Children, n)
	}
	sortTree(node)
	return node, nil
}

// markOverrides marks the files of the workspace's tree that override one
// of the base: the layer it is of, and Base.Mark's.
func (s *Server) markOverrides(node *treeNode) {
	layered, _ := s.Base.FS.(Layered)
	for _, c := range node.Children {
		if c.Dir {
			s.markOverrides(c)
			continue
		}
		info, err := fs.Stat(s.Base.FS, c.Path)
		if err != nil || info.IsDir() {
			continue
		}
		c.Overrides = "base"
		if layered != nil {
			if l := layered.LayerOf(c.Path); l != "" {
				c.Overrides = l
			}
		}
		if s.Base.Mark != nil {
			c.Mark = s.Base.Mark(c.Path)
		}
	}
}

// handleBaseFile reads the file name of the base (GET; ?raw=1 its bytes).
func (s *Server) handleBaseFile(w http.ResponseWriter, r *http.Request, name string) {
	if name == "." {
		writeError(w, http.StatusBadRequest, errOutsideRoot.Error())
		return
	}
	data, err := fs.ReadFile(s.Base.FS, name)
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
	res := map[string]any{"path": path.Join(BasePrefix, name), "content": string(data), "readonly": true}
	if l, ok := s.Base.FS.(Layered); ok {
		res["layer"] = l.LayerOf(name)
	}
	writeJSON(w, res)
}

// copyRequest is a copy of a file or a folder of the base to the
// workspace: Path the base's (":base/common/page.gad"); To where, the same
// path in the workspace when empty.
type copyRequest struct {
	Path string `json:"path"`
	To   string `json:"to"`
}

// CopyTargets are the paths of the workspace a copy of the base's path p
// (a file, or a folder: each of its files) to to ("" the same) writes, and
// the base's names they come from: what the copy asks of a host before it
// is made (an IdeCreate of each).
func (s *Server) CopyTargets(p, to string) (targets, names []string, err error) {
	name, ok := baseName(p)
	if !ok || s.Base == nil {
		return nil, nil, errOutsideRoot
	}
	if to == "" {
		to = name
		if to == "." {
			to = ""
		}
	}
	to = strings.TrimPrefix(path.Clean("/"+to), "/")
	if InBase(to) {
		return nil, nil, errors.New(errReadOnly)
	}
	err = fs.WalkDir(s.Base.FS, name, func(n string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n != name && alwaysIgnoredDir(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(n, name), "/")
		target := to
		if rel != "" {
			target = path.Join(to, rel)
		}
		targets = append(targets, target)
		names = append(names, n)
		return nil
	})
	return targets, names, err
}

// handleCopy copies a file or a folder of the base to the workspace (POST
// copyRequest): none of its files written when one of them is there (409,
// the paths there told).
func (s *Server) handleCopy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req copyRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	targets, names, err := s.CopyTargets(req.Path, req.To)
	switch {
	case errors.Is(err, errOutsideRoot):
		writeError(w, http.StatusBadRequest, err.Error())
		return
	case err != nil && err.Error() == errReadOnly:
		writeError(w, http.StatusForbidden, errReadOnly)
		return
	case err != nil:
		writeError(w, statusForFS(err), err.Error())
		return
	}
	if len(targets) == 0 {
		writeError(w, http.StatusNotFound, "nothing to copy")
		return
	}
	var there []string
	abs := make([]string, len(targets))
	for i, t := range targets {
		a, err := s.resolve(t)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		abs[i] = a
		if _, err := os.Stat(a); err == nil {
			there = append(there, t)
		}
	}
	if len(there) > 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "already in the workspace", "paths": there})
		return
	}
	for i, n := range names {
		data, err := fs.ReadFile(s.Base.FS, n)
		if err == nil {
			err = os.MkdirAll(filepath.Dir(abs[i]), 0o755)
		}
		if err == nil {
			err = os.WriteFile(abs[i], data, 0o644)
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	writeJSON(w, map[string]any{"paths": targets})
}
