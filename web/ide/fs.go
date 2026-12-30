package ide

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// errOutsideRoot is returned when a request path escapes the workspace.
var errOutsideRoot = errors.New("path escapes the workspace root")

// resolve maps a workspace-relative path to an absolute path inside Root,
// rejecting traversal outside the workspace. An empty path resolves to Root.
func (s *Server) resolve(rel string) (string, error) {
	// force absolute, strip .. — by path, not filepath: on Windows the "/:"
	// of "/:base/…" would be a volume's name
	clean := path.Clean("/" + filepath.ToSlash(rel))
	abs := filepath.Join(s.Root, filepath.FromSlash(clean))
	if abs != s.Root && !strings.HasPrefix(abs, s.Root+string(os.PathSeparator)) {
		return "", errOutsideRoot
	}
	return abs, nil
}

// rel returns the workspace-relative, slash-separated form of abs.
func (s *Server) rel(abs string) string {
	r, err := filepath.Rel(s.Root, abs)
	if err != nil {
		return abs
	}
	return filepath.ToSlash(r)
}

// treeNode is one entry in the workspace file tree.
type treeNode struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Dir  bool   `json:"dir"`
	// Layer is the layer of a file of a layered workspace (Layered)
	Layer string `json:"layer,omitempty"`
	// ReadOnly: of the base (Server.Base), never written
	ReadOnly bool `json:"readonly,omitempty"`
	// Overridden: a file of the base the workspace has one over
	Overridden bool `json:"overridden,omitempty"`
	// Overrides is the layer of the base a file of the workspace overrides
	// ("" none); Mark, Base.Mark's of it
	Overrides string      `json:"overrides,omitempty"`
	Mark      string      `json:"mark,omitempty"`
	Children  []*treeNode `json:"children,omitempty"`
}

// sortTree sorts the children of node: the folders first, then by name.
func sortTree(node *treeNode) {
	sort.Slice(node.Children, func(i, j int) bool {
		a, b := node.Children[i], node.Children[j]
		if a.Dir != b.Dir {
			return a.Dir
		}
		return a.Name < b.Name
	})
}

// handleTree returns the workspace file tree. Build/vendor directories are
// always skipped; dot-prefixed (hidden) entries are skipped unless the request
// passes ?hidden=true.
func (s *Server) handleTree(w http.ResponseWriter, r *http.Request) {
	showHidden := r.URL.Query().Get("hidden") == "true"
	root, err := s.buildTree(s.Root, showHidden)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, root)
}

// alwaysIgnoredDir reports whether a directory is always omitted from the tree
// (heavy build/vendor/VCS dirs), regardless of the show-hidden toggle.
func alwaysIgnoredDir(name string) bool {
	switch name {
	case "node_modules", "dist", ".git", ".__tmp", "vendor":
		return true
	}
	return false
}

func (s *Server) buildTree(dir string, showHidden bool) (*treeNode, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	node := &treeNode{Name: filepath.Base(dir), Path: s.rel(dir), Dir: true}
	if node.Path == "." {
		node.Name = filepath.Base(s.Root)
	}
	for _, e := range entries {
		name := e.Name()
		hidden := strings.HasPrefix(name, ".")
		if e.IsDir() {
			if alwaysIgnoredDir(name) || (hidden && !showHidden) {
				continue
			}
			child, err := s.buildTree(filepath.Join(dir, name), showHidden)
			if err != nil {
				return nil, err
			}
			node.Children = append(node.Children, child)
			continue
		}
		if hidden && !showHidden {
			continue
		}
		node.Children = append(node.Children, &treeNode{
			Name: name, Path: s.rel(filepath.Join(dir, name)),
		})
	}
	sort.Slice(node.Children, func(i, j int) bool {
		a, b := node.Children[i], node.Children[j]
		if a.Dir != b.Dir {
			return a.Dir // directories first
		}
		return a.Name < b.Name
	})
	return node, nil
}

// fileRequest is the body for file/mkdir/delete/rename writes.
type fileRequest struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	To      string `json:"to"` // rename target
}

// handleFile reads (GET ?path=; ?raw=1 for its bytes as they are, an image
// to show) or writes (PUT) a workspace file.
func (s *Server) handleFile(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		abs, err := s.resolve(r.URL.Query().Get("path"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if r.URL.Query().Get("raw") != "" {
			serveRaw(w, r, abs)
			return
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			writeError(w, statusForFS(err), err.Error())
			return
		}
		writeJSON(w, map[string]string{"path": s.rel(abs), "content": string(data)})
	case http.MethodPut:
		var req fileRequest
		if err := decodeBody(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		abs, err := s.resolve(req.Path)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if err := os.WriteFile(abs, []byte(req.Content), 0o644); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, map[string]string{"path": s.rel(abs)})
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleMkdir(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req fileRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	abs, err := s.resolve(req.Path)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]string{"path": s.rel(abs)})
}

func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req fileRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	abs, err := s.resolve(req.Path)
	if err != nil || abs == s.Root {
		writeError(w, http.StatusBadRequest, "invalid path")
		return
	}
	if err := os.RemoveAll(abs); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]string{"path": s.rel(abs)})
}

func (s *Server) handleRename(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req fileRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	from, err1 := s.resolve(req.Path)
	to, err2 := s.resolve(req.To)
	if err1 != nil || err2 != nil || from == s.Root {
		writeError(w, http.StatusBadRequest, "invalid path")
		return
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := os.Rename(from, to); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]string{"path": s.rel(to)})
}

// fetchRequest downloads URL into the workspace file Path.
// uploadRequest is the body of an upload: the files, each its path and its
// text (content) or its bytes (base64, a binary file: an image, a font).
type uploadRequest struct {
	Files []struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		Bytes   string `json:"bytes"`
	} `json:"files"`
}

// MaxUploadBody is the most an upload's body may hold (its bytes in base64).
const MaxUploadBody = 32 << 20

// handleUpload writes the files uploaded — text, or bytes in base64 —, each at
// its workspace path; all of them checked before any is written.
func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req uploadRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, MaxUploadBody)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body (or larger than the upload limit)")
		return
	}
	if len(req.Files) == 0 {
		writeError(w, http.StatusBadRequest, "no file")
		return
	}
	type file struct {
		abs  string
		data []byte
	}
	files := make([]file, len(req.Files))
	for i, f := range req.Files {
		abs, err := s.resolve(f.Path)
		if err != nil || abs == s.Root {
			writeError(w, http.StatusBadRequest, "invalid path: "+f.Path)
			return
		}
		data := []byte(f.Content)
		if f.Bytes != "" {
			if data, err = base64.StdEncoding.DecodeString(f.Bytes); err != nil {
				writeError(w, http.StatusBadRequest, f.Path+": bytes are not base64")
				return
			}
		}
		files[i] = file{abs, data}
	}
	paths := make([]string, len(files))
	for i, f := range files {
		if err := os.MkdirAll(filepath.Dir(f.abs), 0o755); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if err := os.WriteFile(f.abs, f.data, 0o644); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		paths[i] = s.rel(f.abs)
	}
	writeJSON(w, map[string]any{"paths": paths})
}

type fetchRequest struct {
	URL  string `json:"url"`
	Path string `json:"path"`
}

// handleFetch downloads a remote http(s) URL and stores it at a workspace path,
// so the explorer's "get from web" action can save a file into the project.
func (s *Server) handleFetch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req fetchRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	u, err := url.Parse(strings.TrimSpace(req.URL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		writeError(w, http.StatusBadRequest, "url must be http(s)")
		return
	}
	abs, err := s.resolve(req.Path)
	if err != nil || abs == s.Root {
		writeError(w, http.StatusBadRequest, "invalid path")
		return
	}

	client := s.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Get(u.String())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		writeError(w, http.StatusBadGateway, "upstream status "+resp.Status)
		return
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := os.WriteFile(abs, data, 0o644); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"path": s.rel(abs), "size": len(data)})
}

func statusForFS(err error) int {
	if os.IsNotExist(err) {
		return http.StatusNotFound
	}
	return http.StatusInternalServerError
}

// serveRaw serves the file at abs as it is, its type by its extension. It is
// shown, never run: a sandbox with no scripts (an SVG opened by itself, an
// HTML), and no sniffing of the type.
func serveRaw(w http.ResponseWriter, r *http.Request, abs string) {
	f, err := os.Open(abs)
	if err != nil {
		writeError(w, statusForFS(err), err.Error())
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		writeError(w, http.StatusBadRequest, "not a file")
		return
	}
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, fi.Name(), fi.ModTime(), f)
}
