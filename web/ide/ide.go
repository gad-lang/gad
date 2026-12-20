// Package ide implements the backend for `gad ide`: a small HTTP server that
// turns a workspace directory into a multi-file editing environment. On top of
// the shared language operations (format / diagnose / run / debug) it adds a
// sandboxed filesystem API rooted at the workspace and read/write access to the
// project's .gad.yaml (the `fmt` formatter settings and the `ide` layout key).
//
// The server is transport-agnostic: New returns a *Server whose Handler can be
// mounted by `gad ide` (serving the bundled React app) or used directly in
// tests.
package ide

import (
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/gad-lang/gad"
)

// Server serves the IDE API for a single workspace directory.
type Server struct {
	// Root is the absolute path of the workspace directory. All filesystem
	// operations are confined to this subtree.
	Root string
	// OpenFile, when set, is a workspace-relative path the UI should open first
	// (used when `gad ide FILE` targets a single file).
	OpenFile string
	// Static, when non-empty, is a directory with the built React app served at
	// the site root.
	Static string
	// Compute selects where the frontend runs compute (run/format/diagnose/debug/
	// eval/inspect/doc): "server" (default — this Go backend) or "wasm" (in the
	// browser via the Gad WASM module). File I/O always uses this server, so the
	// explorer stays real files in both modes. Reported to the UI in /api/ide/
	// workspace so it can build the right (composite) api.
	Compute string
	// HTTPClient fetches remote files for handleFetch. Defaults to
	// http.DefaultClient; overridable in tests.
	HTTPClient *http.Client
	// FS, when set (NewFS), is the workspace, read only: its files seen,
	// nothing written nor run; Root is not used.
	FS fs.FS
	// Name is the workspace's name (FS's; Root's base when not set).
	Name string
	// Base, when set, are files beneath the workspace, read only, seen in
	// its tree under BasePrefix and copied to it (base.go).
	Base *Base

	dbg *DebugManager
}

// New creates a Server for the given workspace path. If path points at a file,
// the workspace root becomes its directory and the file is reported as the
// initial file to open. A relative path is resolved against the process CWD.
func New(path string) (*Server, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, err
	}
	s := &Server{dbg: NewDebugManager()}
	if info.IsDir() {
		s.Root = abs
	} else {
		s.Root = filepath.Dir(abs)
		s.OpenFile = filepath.Base(abs)
	}
	// Debug sessions resolve imports relative to the file's directory and honour
	// the request's module toggles, matching the run path.
	s.dbg.BuildModuleMap = func(req StartRequest) *gad.ModuleMap {
		workdir := s.Root
		if req.Path != "" {
			if abs, err := s.resolve(req.Path); err == nil {
				workdir = filepath.Dir(abs)
			}
		}
		// The file importer compiles imported .gadx modules natively, so nested
		// .gadx imports work for both plain Gad and Gadx entrypoints.
		return buildModuleMap(workdir, requestSourceType(req.Path, req.SourceType), req.Disabled, req.Safe)
	}
	s.dbg.NormalizeFile = s.normalizeDebugFile
	s.dbg.RelativizeValue = s.relativizeValue
	s.dbg.TemplateDelimiter = s.templateDelimiter
	return s, nil
}

// relativizeValue rewrites absolute workspace paths embedded in a rendered value
// (module / compiledFunction ToString carries the file's absolute path) to the
// workspace-relative form, so the UI shows `mathx.gad` instead of a long
// `/abs/…/mathx.gad`.
func (s *Server) relativizeValue(v string) string {
	// Paths embedded in rendered values and s.Root may use different separators
	// on Windows (e.g. a value built with forward slashes vs a backslash root),
	// so strip in slash-normalised form. The remaining relative path is shown
	// with forward slashes, which is also the friendlier form for the UI.
	root := filepath.ToSlash(s.Root)
	v = filepath.ToSlash(v)
	v = strings.ReplaceAll(v, "file:"+root+"/", "")
	v = strings.ReplaceAll(v, root+"/", "")
	return v
}

// normalizeDebugFile maps a debugger source file name to a workspace-relative
// path the UI can open. The main script compiles under the "(main)" sentinel, so
// it maps to mainPath; imported modules carry a "file:<abs>" name, which is made
// relative to the workspace root when it lies inside it.
func (s *Server) normalizeDebugFile(mainPath, engineFile string) string {
	switch engineFile {
	case "", "(main)":
		if mainPath != "" {
			return mainPath
		}
		// No entry path (inline source): keep the sentinel so the frame still
		// has a non-empty file; the UI maps it back to the debugged buffer.
		return "(main)"
	}
	abs := strings.TrimPrefix(engineFile, "file:")
	if !filepath.IsAbs(abs) {
		return engineFile
	}
	// Compare in slash form: module uris are forward-slash while s.Root uses the
	// OS separator (backslash on Windows).
	root := filepath.ToSlash(s.Root)
	slashAbs := filepath.ToSlash(abs)
	if slashAbs == root || strings.HasPrefix(slashAbs, root+"/") {
		return s.rel(abs)
	}
	return engineFile
}

// Handler returns the HTTP handler exposing the IDE API (and, if Static is set,
// the bundled web app).
func (s *Server) Handler() http.Handler {
	if s.FS != nil {
		return s.fsHandler()
	}
	mux := http.NewServeMux()

	// Workspace metadata.
	mux.HandleFunc("/api/ide/workspace", s.handleWorkspace)

	// Filesystem.
	mux.HandleFunc("/api/ide/tree", s.handleTree)
	mux.HandleFunc("/api/ide/file", s.handleFile)     // GET ?path / PUT
	mux.HandleFunc("/api/ide/mkdir", s.handleMkdir)   // POST
	mux.HandleFunc("/api/ide/delete", s.handleDelete) // POST
	mux.HandleFunc("/api/ide/rename", s.handleRename) // POST
	mux.HandleFunc("/api/ide/fetch", s.handleFetch)   // POST (download URL -> file)
	mux.HandleFunc("/api/ide/upload", s.handleUpload) // POST (files uploaded, text or bytes)

	// Config (.gad.yaml).
	mux.HandleFunc("/api/ide/config", s.handleConfig) // GET / PUT

	// Language ops.
	mux.HandleFunc("/api/ide/format", s.handleFormat)       // POST
	mux.HandleFunc("/api/ide/symbols", s.handleSymbols)     // POST
	mux.HandleFunc("/api/ide/transpile", s.handleTranspile) // POST
	mux.HandleFunc("/api/ide/doc", s.handleDoc)             // POST
	mux.HandleFunc("/api/ide/doc-gen", s.handleDocGen)      // POST
	mux.HandleFunc("/api/ide/diagnose", s.handleDiagnose)   // POST
	mux.HandleFunc("/api/ide/run", s.handleRun)             // POST
	mux.HandleFunc("/api/ide/eval", s.handleEval)           // POST
	mux.HandleFunc("/api/ide/inspect", s.handleInspect)     // POST
	mux.HandleFunc("/api/ide/modules", s.handleModules)     // GET
	mux.HandleFunc("/api/ide/git/", s.serveGit)             // the repository's (git.go)

	// Debug (shares the request/response protocol used by web/server).
	mux.HandleFunc("/api/ide/debug/start", postOnly(s.dbg.HandleStart))
	mux.HandleFunc("/api/ide/debug/command", postOnly(s.dbg.HandleCommand))
	mux.HandleFunc("/api/ide/debug/eval", postOnly(s.dbg.HandleEval))

	if s.Static != "" {
		mux.Handle("/", spaFileServer(s.Static))
	}
	if s.Base != nil {
		return withCORS(s.withBase(mux))
	}
	return withCORS(mux)
}

// --- HTTP helpers -----------------------------------------------------------

func (s *Server) handleWorkspace(w http.ResponseWriter, r *http.Request) {
	compute := s.Compute
	if compute == "" {
		compute = "server"
	}
	if s.FS != nil {
		// nothing to be done with the files
		writeJSON(w, map[string]any{"root": "/", "name": s.Name, "openFile": "", "compute": compute, "git": false,
			"readonly": true, "actions": map[string]bool{"create": false, "edit": false, "rename": false, "move": false,
				"delete": false, "import": false}})
		return
	}
	writeJSON(w, map[string]any{
		"root":     s.Root,
		"name":     filepath.Base(s.Root),
		"openFile": s.OpenFile,
		"compute":  compute,
		// a repository in it — the workspace's, a folder's —: the Changes and
		// Git panels (git.go), each on the repository of the file open
		"git": len(s.GitRepos(r.Context())) > 0,
		// the Changes panel commits (git/commit/new)
		"gitCommit": true,
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// decodeBody decodes a JSON request body (capped at 8 MiB) into v.
func decodeBody(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(v)
}

func postOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		h(w, r)
	}
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// spaFileServer serves dir, falling back to index.html for client routes.
func spaFileServer(dir string) http.Handler {
	fileServer := http.FileServer(http.Dir(dir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := filepath.Join(dir, filepath.Clean(r.URL.Path))
		if info, err := os.Stat(p); err != nil || info.IsDir() {
			if r.URL.Path != "/" {
				if _, err := os.Stat(filepath.Join(dir, "index.html")); err == nil {
					http.ServeFile(w, r, filepath.Join(dir, "index.html"))
					return
				}
			}
		}
		fileServer.ServeHTTP(w, r)
	})
}
