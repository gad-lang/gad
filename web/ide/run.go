package ide

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/gad-lang/gad"
	"github.com/gad-lang/gad/gadconfig"
	"github.com/gad-lang/gad/gadx"
	"github.com/gad-lang/gad/importers"
	"github.com/gad-lang/gad/langsym"
	"github.com/gad-lang/gad/parser"
	"github.com/gad-lang/gad/parser/node"
	"github.com/gad-lang/gad/stdlib/helper"
	"github.com/gad-lang/gad/web/gadbridge"
)

// builtinModules lists the importable stdlib modules the IDE run/debug dialog
// can toggle. unsafe marks modules disabled when the workspace runs in safe
// mode (filesystem / network access).
var builtinModules = []moduleInfo{
	{Name: "time"}, {Name: "strings"}, {Name: "fmt"}, {Name: "json"},
	{Name: "path"}, {Name: "encoding/base64"}, {Name: "compress/flate"},
	{Name: "http", Unsafe: true}, {Name: "os", Unsafe: true},
	{Name: "filepath", Unsafe: true},
}

type moduleInfo struct {
	Name   string `json:"name"`
	Unsafe bool   `json:"unsafe"`
}

// requestSourceType is the dialect a run/debug request's source is written in:
// its sourceType ("gad" | "gadTemplate" | "gadx") when given — the buffer may
// not be saved as its dialect yet — else the path's extension.
func requestSourceType(path, sourceType string) gad.SourceKind {
	if kind, ok := gad.ParseSourceKind(sourceType); ok {
		return kind
	}
	return gad.SourceKindForExt(path)
}

// buildModuleMap creates a module map with the stdlib builtin modules (honouring
// safe mode and per-module disables) and a file importer rooted at workdir so
// relative imports resolve. sourceType is the dialect of the code importing: it
// sets the order a name without an extension resolves in (a Gadx source
// prefers .gadx; see gad.SourceExtensionsFor). Shared by run and debug.
func buildModuleMap(workdir string, sourceType gad.SourceKind, disabled []string, safe bool) *gad.ModuleMap {
	mb := helper.NewModuleMapBuilder()
	mb.Safe = safe
	mb.Disabled = make(map[string]bool, len(disabled))
	for _, n := range disabled {
		mb.Disabled[n] = true
	}
	mm := mb.Build()
	// helper only honours Disabled for the unsafe modules; remove any other
	// requested module from the built map so every toggle takes effect.
	for _, n := range disabled {
		mm.Remove(n)
	}
	mm.SetExtImporter(&importers.FileImporter{
		WorkDir:    workdir,
		SourceKind: sourceType,
		FileReader: importers.ShebangReadFile,
	})
	return mm
}

// templateDelimiter returns the mixed-mode start/end delimiter from the
// `template:` section of the workspace config (.gad/gad.yaml) (`start_delimiter`
// / `end_delimiter`), falling back to parser.DefaultMixedDelimiter for any side
// not set. Mirrors the CLI's loadTemplateConfig (cmd/gad/cmd.go).
func (s *Server) templateDelimiter() parser.MixedDelimiter {
	delim := parser.DefaultMixedDelimiter
	doc, err := s.readConfigFile(gadconfig.File(s.Root))
	if err != nil {
		return delim
	}
	cfg, ok := doc["template"].(map[string]any)
	if !ok {
		return delim
	}
	if v, ok := cfg["start_delimiter"].(string); ok && v != "" {
		delim.Start = []rune(v)
	}
	if v, ok := cfg["end_delimiter"].(string); ok && v != "" {
		delim.End = []rune(v)
	}
	return delim
}

// applyTemplateMode enables mixed (template) parsing on opts for `.gadt` files,
// using the workspace-configured delimiters (or defaults). Text outside the
// delimiters is emitted literally and `{%= … %}` / `{% … %}` tags are evaluated,
// mirroring `gad run` (cmd/gad/main.go). No-op for non-template paths.
func (s *Server) applyTemplateMode(opts *gad.CompileOptions, path string) {
	if !strings.HasSuffix(path, ".gadt") {
		return
	}
	opts.ParserOptions.Mode |= parser.ParseMixed
	opts.ScannerOptions.Mode |= parser.ScanMixed | parser.ScanConfigDisabled
	opts.ScannerOptions.MixedDelimiter = s.templateDelimiter()
}

// handleModules lists the toggleable builtin modules.
func (s *Server) handleModules(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, builtinModules)
}

// evalRequest evaluates a single expression for the Evaluate panel. Source, when
// set, is prepended as context (the file's top-level definitions); the result is
// rendered with repr() when Repr is set, otherwise str().
type evalRequest struct {
	Expr     string   `json:"expr"`
	Repr     bool     `json:"repr"`
	Source   string   `json:"source"`   // optional prelude (file context)
	Path     string   `json:"path"`     // for relative imports
	Disabled []string `json:"disabled"` // builtin modules to disable
	Safe     bool     `json:"safe"`
}

// evalResult is the outcome of evaluating an expression.
type evalResult struct {
	OK     bool   `json:"ok"`
	Value  string `json:"value"`
	Error  string `json:"error"`
	Stdout string `json:"stdout"` // output produced while evaluating (prelude side effects)
}

// handleEval evaluates an expression in a fresh VM (optionally seeded with the
// file as a prelude) and returns its str()/repr() rendering. It does not run in a
// paused debug frame — the panel re-requests on step to refresh.
func (s *Server) handleEval(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req evalRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(req.Expr) == "" {
		writeJSON(w, evalResult{OK: false, Error: "empty expression"})
		return
	}

	render := "str"
	if req.Repr {
		render = "repr"
	}
	// Build the evaluation script: the file context's top-level returns are
	// stripped so its definitions are in scope but its return value does not mask
	// the expression result.
	script := gadbridge.EvalSource(req.Source, req.Expr, render)

	workdir := s.Root
	if req.Path != "" {
		if abs, err := s.resolve(req.Path); err == nil {
			workdir = filepath.Dir(abs)
		}
	}

	res := s.run(script, workdir, runRequest{Disabled: req.Disabled, Safe: req.Safe})
	out := evalResult{OK: res.OK, Stdout: res.Stdout}
	if res.OK {
		out.Value = s.relativizeValue(res.Result)
	} else {
		out.Error = res.Stderr
		if out.Error == "" && len(res.Diagnostics) > 0 {
			d := res.Diagnostics[0]
			out.Error = fmt.Sprintf("%d:%d %s", d.Line, d.Column, d.Message)
		}
	}
	writeJSON(w, out)
}

// formatRequest carries source for format/diagnose. SourceType selects the
// dialect for diagnostics ("gad" | "gadTemplate" | "gadx"); empty means "gad".
type formatRequest struct {
	Source     string `json:"source"`
	SourceType string `json:"sourceType"`
}

func (s *Server) handleFormat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req formatRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	writeJSON(w, gadbridge.Format(req.Source))
}

// symbolsRequest is the source whose structure is asked: Path (or SourceType:
// "gadx", "gadTemplate") says its dialect.
type symbolsRequest struct {
	Source     string `json:"source"`
	Path       string `json:"path"`
	SourceType string `json:"sourceType"`
}

// handleSymbols answers the structure of a source (the Structure panel): its
// declarations as a tree — `gad symbols` —, what parsed of a source being
// edited.
func (s *Server) handleSymbols(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req symbolsRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	name := req.Path
	switch req.SourceType {
	case "gadx":
		name = "source.gadx"
	case "gadTemplate", "gadt", "template":
		name = "source.gadt"
	}
	if name == "" {
		name = "source.gad"
	}
	syms := []langsym.OutlineSym{}
	if file, sf, _ := langsym.ParseFile(name, []byte(req.Source), nil); file != nil {
		if o := langsym.Outline(file, sf); o != nil {
			syms = o
		}
	}
	writeJSON(w, syms)
}

// transpileRequest carries source to transpile. Mixed selects template
// (`.gadt`) parsing; the override fields fall back to the workspace `transpile`
// config and then the built-in defaults.
type transpileRequest struct {
	Source          string `json:"source"`
	Path            string `json:"path"` // used only to infer mixed mode from .gadt
	Mixed           bool   `json:"mixed"`
	RawStrFuncStart string `json:"rawStrFuncStart"`
	RawStrFuncEnd   string `json:"rawStrFuncEnd"`
	WriteFunc       string `json:"writeFunc"`
}

// transpileOptions builds the effective node.TranspileOptions from the request,
// the workspace `transpile` config key and the built-in defaults (in that order
// of precedence).
func (s *Server) transpileOptions(req transpileRequest) *node.TranspileOptions {
	opts := gad.TranspileOptions() // defaults

	// Workspace config: transpile.{rawStrFuncStart,rawStrFuncEnd,writeFunc}.
	if doc, err := s.readConfigFile(gadconfig.File(s.Root)); err == nil {
		if cfg, ok := doc["transpile"].(map[string]any); ok {
			if v, ok := cfg["rawStrFuncStart"].(string); ok {
				opts.RawStrFuncStart = v
			}
			if v, ok := cfg["rawStrFuncEnd"].(string); ok {
				opts.RawStrFuncEnd = v
			}
			if v, ok := cfg["writeFunc"].(string); ok {
				opts.WriteFunc = v
			}
		}
	}

	// Per-request overrides win.
	if req.RawStrFuncStart != "" {
		opts.RawStrFuncStart = req.RawStrFuncStart
	}
	if req.RawStrFuncEnd != "" {
		opts.RawStrFuncEnd = req.RawStrFuncEnd
	}
	if req.WriteFunc != "" {
		opts.WriteFunc = req.WriteFunc
	}
	return opts
}

// handleTranspile transpiles a Gad/template source to plain Gad write(...) calls.
func (s *Server) handleTranspile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req transpileRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	mixed := req.Mixed || strings.HasSuffix(req.Path, ".gadt")
	writeJSON(w, gadbridge.Transpile(req.Source, mixed, s.transpileOptions(req)))
}

// handleDoc returns the doc comments (`/?`, `/??`, `/???`) of a source, for the
// doc-comment side panel.
// inspectRequest inspects the value of an expression for the tree navigator.
// When Session is set the expression is evaluated in the paused debug frame;
// otherwise it runs standalone with Source as a prelude.
type inspectRequest struct {
	Session string `json:"session"`
	Expr    string `json:"expr"`
	Source  string `json:"source"`
	Path    string `json:"path"`
	// SourceType is Source's dialect ("gad" | "gadTemplate" | "gadx"), for the
	// order imports without an extension resolve in (empty: Path's).
	SourceType string   `json:"sourceType"`
	Disabled   []string `json:"disabled"`
	Safe       bool     `json:"safe"`
}

// handleInspect evaluates Expr and returns its tree-navigator description (type,
// value and, for containers, its immediate children with Gad accessors).
func (s *Server) handleInspect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req inspectRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(req.Expr) == "" {
		writeJSON(w, map[string]any{"ok": false, "error": "empty expression"})
		return
	}

	var (
		obj gad.Object
		err error
	)
	if req.Session != "" {
		obj, err = s.dbg.evalObject(req.Session, req.Expr)
	} else {
		workdir := s.Root
		if req.Path != "" {
			if abs, e := s.resolve(req.Path); e == nil {
				workdir = filepath.Dir(abs)
			}
		}
		obj, err = s.evalObject(req.Source, req.Expr, workdir, runRequest{
			Path: req.Path, SourceType: req.SourceType, Disabled: req.Disabled, Safe: req.Safe,
		})
	}
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	insp := gadbridge.InspectObject(nil, obj)
	// Show workspace-relative paths in module/function renderings.
	insp.Value = s.relativizeValue(insp.Value)
	for i := range insp.Entries {
		insp.Entries[i].Value = s.relativizeValue(insp.Entries[i].Value)
	}
	writeJSON(w, map[string]any{"ok": true, "inspect": insp})
}

// evalObject compiles `<prelude>\nreturn (expr)` (prelude returns stripped) and
// runs it, returning the resulting object for inspection.
func (s *Server) evalObject(source, expr, workdir string, req runRequest) (gad.Object, error) {
	script := gadbridge.EvalSource(source, expr, "")
	builtins := gad.NewBuiltins()
	st := gad.NewSymbolTable(builtins.NameSet)
	mm := buildModuleMap(workdir, requestSourceType(req.Path, req.SourceType), req.Disabled, req.Safe)
	res, err := gad.Compile(st, []byte(script), gad.CompileOptions{
		CompilerOptions: gad.CompilerOptions{ModuleMap: mm},
	})
	if err != nil {
		return nil, err
	}
	var stdout, stderr bytes.Buffer
	return gad.NewVM(builtins.Build(), res.Bytecode).SetRecover(true).RunOpts(&gad.RunOpts{
		StdOut: &stdout, StdErr: &stderr,
	})
}

func (s *Server) handleDoc(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req formatRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	writeJSON(w, map[string]any{"docs": gadbridge.DocComments(req.Source)})
}

// docGenRequest asks the documentation generated (`gad doc`) of a source in a
// mode: render-html / html, render-md / md, or an encoding (DocEncode's).
type docGenRequest struct {
	Source     string `json:"source"`
	SourceType string `json:"sourceType"`
	Mode       string `json:"mode"`
}

// handleDocGen answers IdeApi.docGen: {ok, mode, html|markdown|text} or
// {ok: false, error} — the same the browser's (WASM) backend does.
func (s *Server) handleDocGen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req docGenRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	typ := req.SourceType
	if typ == "" {
		typ = "gad"
	}
	res := map[string]any{"ok": true, "mode": req.Mode}
	var err error
	switch req.Mode {
	case "", "render-html", "html":
		var out string
		if out, err = gadbridge.DocHTML(req.Source, typ); err == nil {
			res["html"] = out
		}
	case "render-md", "md":
		var out string
		if out, err = gadbridge.Doc(req.Source, typ); err == nil {
			res["markdown"] = out
		}
	default:
		var out string
		if out, err = gadbridge.DocEncode(req.Source, typ, req.Mode); err == nil {
			res["text"] = out
		}
	}
	if err != nil {
		res = map[string]any{"ok": false, "mode": req.Mode, "error": err.Error()}
	}
	writeJSON(w, res)
}

func (s *Server) handleDiagnose(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req formatRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	st := req.SourceType
	if st == "" {
		st = "gad"
	}
	writeJSON(w, map[string]any{"diagnostics": gadbridge.DiagnoseSource(req.Source, st)})
}

// runRequest configures a run. Source defaults to the named file's content when
// empty so the UI can run a saved file directly.
type runRequest struct {
	Path string `json:"path"` // workspace-relative, for imports + saved source
	// SourceType is the dialect of Source ("gad" | "gadTemplate" | "gadx"); it
	// selects the resolution order of imports written without an extension
	// (empty: from Path's extension).
	SourceType string   `json:"sourceType"`
	Source     string   `json:"source"`   // overrides on-disk content when set
	Args       []string `json:"args"`     // CLI-style positional arguments
	Disabled   []string `json:"disabled"` // builtin modules to disable
	Safe       bool     `json:"safe"`     // disable all unsafe modules
	// Output capture. SaveStdout / SaveStderr name workspace-relative files for
	// each stream; when Combine is set both streams are written (interleaved as
	// stdout then stderr) to SaveStdout only. SaveOut is the legacy combined
	// field, kept for compatibility (treated as SaveStdout + Combine).
	SaveStdout string `json:"saveStdout"`
	SaveStderr string `json:"saveStderr"`
	Combine    bool   `json:"combine"`
	SaveOut    string `json:"saveOut"`
	// TagEncode, for a gadx entrypoint, encodes the returned tag as "json"/"yaml"
	// instead of rendering it as HTML ("" renders).
	TagEncode string `json:"tagEncode"`
}

// saveOutputs persists a run's stdout/stderr to the requested workspace files.
func (s *Server) saveOutputs(req runRequest, res gadbridge.RunResult) {
	stdoutFile, stderrFile, combine := req.SaveStdout, req.SaveStderr, req.Combine
	if req.SaveOut != "" && stdoutFile == "" {
		stdoutFile, combine = req.SaveOut, true // legacy combined field
	}
	write := func(rel, content string) {
		if rel == "" {
			return
		}
		if abs, err := s.resolve(rel); err == nil {
			_ = os.MkdirAll(filepath.Dir(abs), 0o755)
			_ = os.WriteFile(abs, []byte(content), 0o644)
		}
	}
	if combine {
		write(stdoutFile, res.Stdout+res.Stderr)
		return
	}
	write(stdoutFile, res.Stdout)
	write(stderrFile, res.Stderr)
}

// handleRun compiles and runs source with the requested module map and
// arguments, optionally persisting the combined output to a workspace file.
func (s *Server) handleRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req runRequest
	if err := decodeBody(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	src := req.Source
	workdir := s.Root
	if req.Path != "" {
		abs, err := s.resolve(req.Path)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		workdir = filepath.Dir(abs)
		if src == "" {
			data, err := os.ReadFile(abs)
			if err != nil {
				writeError(w, statusForFS(err), err.Error())
				return
			}
			src = string(data)
		}
	}

	res := s.run(src, workdir, req)
	s.saveOutputs(req, res)
	writeJSON(w, res)
}

// run compiles and executes src, mirroring gadbridge.RunResult but honouring the
// IDE's module map, arguments and safe-mode toggles.
func (s *Server) run(src, workdir string, req runRequest) gadbridge.RunResult {
	builtins := newBuiltins(req.Path)
	st := gad.NewSymbolTable(builtins.NameSet)

	mm := buildModuleMap(workdir, requestSourceType(req.Path, req.SourceType), req.Disabled, req.Safe)

	opts := gad.CompileOptions{
		CompilerOptions: gad.CompilerOptions{ModuleMap: mm},
	}
	// The default file importer (buildModuleMap) already compiles imported .gadx
	// modules natively; only apply .gadt template mode for non-gadx entrypoints.
	if !isGadx(req.Path) {
		s.applyTemplateMode(&opts, req.Path)
	}

	cr, err := compileFor(st, []byte(src), req.Path, opts)
	if err != nil {
		return gadbridge.RunResult{OK: false, Diagnostics: gadbridge.ErrorDiagnostics(err)}
	}

	args := gad.Args{}
	if len(req.Args) > 0 {
		arr := make(gad.Array, len(req.Args))
		for i, a := range req.Args {
			arr[i] = gad.Str(a)
		}
		args = append(args, arr)
	}

	// Surface compiler warnings in the STDERR panel, before the program's own
	// stderr output.
	stderr := bytes.Buffer{}
	stderr.WriteString(warningsText(cr.Warnings))
	var stdout bytes.Buffer
	vm := gad.NewVM(builtins.Build(), cr.Bytecode).SetRecover(true)
	ret, runErr := vm.RunOpts(&gad.RunOpts{
		Args:   args,
		StdOut: &stdout,
		StdErr: &stderr,
	})
	res := gadbridge.RunResult{OK: runErr == nil, Stdout: stdout.String(), Stderr: stderr.String()}
	if runErr != nil {
		res.Diagnostics = gadbridge.ErrorDiagnostics(runErr)
		if res.Stderr == "" {
			res.Stderr = runErr.Error()
		}
		return res
	}
	// A gadx entrypoint returns its rendered tree as a gadx.Element: render it to
	// stdout as HTML (default), or encode it as JSON/YAML when TagEncode is set —
	// rather than echoing the tag as the run's "result".
	if el, ok := ret.(gadx.Element); ok {
		if req.TagEncode != "" {
			if enc, eerr := gadx.EncodeElement(el, req.TagEncode); eerr == nil {
				stdout.Write(enc)
			} else {
				res.Stderr += eerr.Error()
			}
		} else {
			_, _ = el.WriteTo(vm, &stdout)
		}
		res.Stdout = stdout.String()
	} else if ret != nil && ret != gad.Nil {
		res.Result = ret.ToString()
	}
	return res
}
