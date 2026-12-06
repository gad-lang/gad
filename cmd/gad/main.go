// Copyright (c) 2020-2023 Ozan Hacıbekiroğlu.
// Use of this source code is governed by a MIT License
// that can be found in the LICENSE file.

//go:build !js
// +build !js

package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gad-lang/gad"
	"github.com/gad-lang/gad/gadx"
	"github.com/gad-lang/gad/parser"
	"github.com/gad-lang/gad/parser/node"
	"github.com/gad-lang/gad/stdlib/helper"
	cc "github.com/moisespsena-go/command-context"
	"github.com/peterh/liner"

	"github.com/gad-lang/gad/importers"
	"github.com/gad-lang/gad/token"
)

const (
	title         = "Gad"
	promptPrefix  = ">>> "
	promptPrefix2 = "... "

	builtinRetName = "$mainRet$"
)

var (
	noOptimizer     bool
	traceEnabled    bool
	traceParser     bool
	traceOptimizer  bool
	traceCompiler   bool
	safe            bool
	writeBytecode   bool
	disabledModules map[string]bool

	// Template/mixed-mode execution options (set by --template* flags).
	templateMode       bool
	templateStartDelim string
	templateEndDelim   string
	// tagEncode ("json"/"yaml") encodes a .gadx entrypoint's returned tag instead
	// of rendering it as HTML (set by --tag-encode).
	tagEncode string
)

var suggestions []suggest
var initialSuggLen int

// Sentinel errors for repl.
var (
	errExit  = errors.New("exit")
	errReset = errors.New("reset")
)

var (
	sourcePath    = importers.PathList(filepath.SplitList(os.Getenv("GADPATH")))
	scriptGlobals = &gad.SyncDict{
		Value: gad.Dict{
			"Gosched": &gad.Function{
				FuncName: "Gosched",
				Value: func(gad.Call) (gad.Object, error) {
					runtime.Gosched()
					return gad.Nil, nil
				},
			},
			"SOURCE_PATH": func() gad.Object {
				v := gad.MustNewReflectValue(&sourcePath).(*gad.ReflectSlice)
				v.Options.ToStr = func() string {
					arr := make(gad.Array, len(sourcePath))
					for i, v := range sourcePath {
						arr[i] = gad.Str(v)
					}
					return arr.ToString()
				}
				return v
			}(),
		},
	}
)

type suggest struct {
	text        string
	description string
	typ         string
}

type repl struct {
	ctx          context.Context
	eval         *gad.Eval
	out          io.Writer
	commands     map[string]func(string) error
	script       *bytes.Buffer
	lastBytecode *gad.Bytecode
	lastResult   gad.Object
	isMultiline  bool
	builtinRet   gad.BuiltinType
}

var moduleSpec = gad.NewModuleSpecFromName("(repl)", func(s *gad.ModuleSpec) {
	s.Flags |= gad.ModuleMain
})

func newREPL(ctx context.Context, stdout io.Writer) *repl {
	builtins := gad.NewBuiltins().Build()

	opts := gad.CompileOptions{CompilerOptions: gad.CompilerOptions{
		ModuleMap:         DefaultModuleMap(".", &sourcePath),
		EmbededdMap:       DefaultEmbedMap("."),
		OptimizerMaxCycle: gad.TraceCompilerOptions.OptimizerMaxCycle,
		TraceParser:       traceParser,
		TraceOptimizer:    traceOptimizer,
		TraceCompiler:     traceCompiler,
		OptimizeConst:     !noOptimizer,
		OptimizeExpr:      !noOptimizer,
	}}

	if stdout == nil {
		stdout = os.Stdout
	}

	if traceEnabled {
		opts.Trace = stdout
	}

	eval := gad.NewEval(builtins, defaultSymbolTable(builtins.Builtins().NameSet), opts, &gad.RunOpts{
		Globals:  scriptGlobals,
		ReadFile: rootsReadFile(".", &sourcePath),
	})

	eval.VM.Builtins = builtins

	r := &repl{
		ctx:        ctx,
		eval:       eval,
		out:        stdout,
		script:     bytes.NewBuffer(nil),
		builtinRet: builtins.Set(builtinRetName, gad.Nil),
	}

	r.setSymbolSuggestions()

	r.commands = map[string]func(string) error{
		".commands":      r.cmdCommands,
		".builtins":      r.cmdBuiltins,
		".keywords":      r.cmdKeywords,
		".bytecode":      r.cmdBytecode,
		".gc":            r.cmdGC,
		".globals":       r.cmdGlobals,
		".globals+":      r.cmdGlobalsVerbose,
		".locals":        r.cmdLocals,
		".locals+":       r.cmdLocalsVerbose,
		".return":        r.cmdReturn,
		".return+":       r.cmdReturnVerbose,
		".symbols":       r.cmdSymbols,
		".symbols+":      r.cmdSymbolsVerbose,
		".modules_cache": r.cmdModulesCache,
		".memory_stats":  r.cmdMemoryStats,
		".reset":         func(string) error { return errReset },
		".exit":          func(string) error { return errExit },
	}
	return r
}

func (r *repl) setRet(val gad.Object) {
	r.eval.VM.Builtins.Update(r.builtinRet, val)
}

func (r *repl) cmdCommands(_ string) error {
	suggs, pad := r.rangeSuggestions(
		func(s suggest) bool { return s.typ == "" },
	)
	r.printSuggestions(suggs, pad)
	return nil
}

func (r *repl) cmdBuiltins(_ string) error {
	suggs, pad := r.rangeSuggestions(
		func(s suggest) bool {
			return s.typ == "builtin" && !strings.HasPrefix(s.text, ":")
		},
	)
	sort.Slice(suggs, func(i, j int) bool {
		return suggs[i].description < suggs[j].description ||
			suggs[i].text < suggs[j].text
	})
	r.printSuggestions(suggs, pad)
	return nil
}

func (r *repl) cmdKeywords(_ string) error {
	suggs, pad := r.rangeSuggestions(
		func(s suggest) bool { return s.typ == "keyword" },
	)
	r.printSuggestions(suggs, pad)
	return nil
}

func (r *repl) cmdSymbols(_ string) error {
	suggs, pad := r.rangeSuggestions(
		func(s suggest) bool { return s.typ == "symbol" },
	)
	r.printSuggestions(suggs, pad)
	return nil
}

func (*repl) rangeSuggestions(filter func(suggest) bool) ([]suggest, int) {
	var suggs []suggest
	var maxtext int
	for _, v := range suggestions {
		if !filter(v) {
			continue
		}
		suggs = append(suggs, v)
		if maxtext < len(v.text) {
			maxtext = len(v.text)
		}
	}
	return suggs, maxtext
}

func (r *repl) printSuggestions(suggs []suggest, maxtext int) {
	const spaces = "                                                           "
	for _, cmd := range suggs {
		_, _ = fmt.Fprintf(r.out, "%s", cmd.text)
		if len(cmd.description) > 0 {
			_, _ = fmt.Fprintf(r.out, "%s", spaces[:maxtext-len(cmd.text)])
			_, _ = fmt.Fprintf(r.out, "\t%v", cmd.description)
		}
		_, _ = fmt.Fprintln(r.out)
	}
}

func (r *repl) cmdBytecode(_ string) error {
	_, _ = fmt.Fprintf(r.out, "%s\n", r.lastBytecode)
	return nil
}

func (*repl) cmdGC(_ string) error {
	runtime.GC()
	return nil
}

func (r *repl) cmdGlobals(_ string) error {
	_, _ = fmt.Fprintf(r.out, "%+v\n", r.eval.Globals)
	return nil
}

func (r *repl) cmdGlobalsVerbose(_ string) error {
	_, _ = fmt.Fprintf(r.out, "%#v\n", r.eval.Globals)
	return nil
}

func (r *repl) cmdLocals(_ string) error {
	_, _ = fmt.Fprintf(r.out, "%+v\n", r.eval.Locals)
	return nil
}

func (r *repl) cmdLocalsVerbose(_ string) error {
	fmt.Fprintf(r.out, "%#v\n", r.eval.Locals)
	return nil
}

func (r *repl) cmdReturn(_ string) error {
	_, _ = fmt.Fprintf(r.out, "%#v\n", r.lastResult)
	return nil
}

func (r *repl) cmdReturnVerbose(_ string) error {
	if r.lastResult != nil {
		_, _ = fmt.Fprintf(r.out,
			"GoType:%[1]T, OpDotName:%[2]s, Value:%#[1]v\n",
			r.lastResult, r.lastResult.Type().Name())
	} else {
		_, _ = fmt.Fprintln(r.out, gad.ReprQuote("nil"))
	}
	return nil
}

func (r *repl) cmdSymbolsVerbose(_ string) error {
	_, _ = fmt.Fprintf(r.out, "%v\n", r.eval.SymbolTable().Symbols())
	return nil
}

func (r *repl) cmdMemoryStats(_ string) error {
	// writeMemStats writes the formatted current, total and OS memory
	// being used. As well as the number of garbage collection cycles completed.
	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	_, _ = fmt.Fprintf(r.out, "ToInterface Memory Stats see: "+
		"https://golang.org/pkg/runtime/#MemStats\n\n")
	_, _ = fmt.Fprintf(r.out, "HeapAlloc = %s", humanFriendlySize(m.HeapAlloc))
	_, _ = fmt.Fprintf(r.out, "\tHeapObjects = %v", m.HeapObjects)
	_, _ = fmt.Fprintf(r.out, "\tSys = %s", humanFriendlySize(m.Sys))
	_, _ = fmt.Fprintf(r.out, "\tNumGC = %v\n", m.NumGC)
	return nil
}

func (r *repl) cmdModulesCache(_ string) error {
	_, _ = fmt.Fprintf(r.out, "%v\n", r.eval.ModulesCache)
	return nil
}

func (r *repl) writeString(msg string) {
	_, _ = fmt.Fprint(r.out, msg)
	_, _ = fmt.Fprintln(r.out)
}

func (r *repl) execute(line string) error {
	switch {
	case !r.isMultiline && line == "":
		return nil
	case !r.isMultiline && len(line) > 0 && line[0] == '.':
		cmd := strings.Fields(line)[0]
		if fn, ok := r.commands[cmd]; ok {
			return fn(line)
		}
	case strings.HasSuffix(line, "\\"):
		r.isMultiline = true
		r.script.WriteString(line[:len(line)-1])
		r.script.WriteString("\n")
		return nil
	}

	r.script.WriteString(line)

	r.executeScript()

	r.isMultiline = false
	r.setSymbolSuggestions()
	r.script.Reset()
	return nil
}

func (r *repl) compileExecuteFile(pf *parser.File) (bc *gad.Bytecode, ret gad.Object, ok bool, err error) {
	var res *gad.CompileResult
	if res, err = gad.CompileFile(r.eval.SymbolTable(), moduleSpec, pf, r.eval.Opts); err == nil {
		printCompileWarnings(os.Stderr, res.Warnings)
		bc = res.Bytecode
	}

	defer func() {
		if err != nil {
			r.writeString(fmt.Sprintf("\n!   %+v", err))
		}
	}()

	if err != nil {
		return
	}

	ret, err = r.eval.Run(r.ctx, bc)

	if err != nil {
		return
	}

	ok = true
	return
}

func (r *repl) compileExecuteScript(script []byte) (f *parser.File, bc *gad.Bytecode, ret gad.Object, ok bool, err error) {
	var res *gad.CompileResult
	if res, err = gad.CompileModule(r.eval.SymbolTable(), moduleSpec, script, r.eval.Opts); err == nil {
		printCompileWarnings(os.Stderr, res.Warnings)
		f, bc = res.File, res.Bytecode
	}

	defer func() {
		if err != nil {
			r.writeString(fmt.Sprintf("\n!   %+v", err))
		}
	}()

	if err != nil {
		return
	}

	ret, err = r.eval.Run(r.ctx, bc)

	if err != nil {
		return
	}

	ok = true
	return
}

func (r *repl) executeScript() error {
	f, bc, ret, ok, err := r.compileExecuteScript(r.script.Bytes())
	if !ok {
		return err
	}

	r.lastBytecode = bc
	r.lastResult = ret

	runRet := func(v node.Expr) {
		f.Stmts = node.Stmts{node.SReturn(v.Pos(), v)}
		if _, ret, ok, err = r.compileExecuteFile(f); ok {
			r.lastResult = ret
		}
	}

	if ret == gad.Nil {
		switch t := f.Stmts[len(f.Stmts)-1].(type) {
		case *node.FuncStmt:
			runRet(t.Func.Type.NameExpr)
		case *node.FuncWithMethodsStmt:
			runRet(t.NameExpr)
		}
	}

	switch v := r.lastResult.(type) {
	case gad.Str:
		r.writeString(fmt.Sprintf("\n↩   %q", string(v)))
	case gad.RawStr:
		r.writeString(fmt.Sprintf("\n↩   %q", string(v)))
	case gad.Char:
		r.writeString(fmt.Sprintf("\n↩   %q", rune(v)))
	default:
		if !gad.IsPrimitive(r.lastResult) {
			r.setRet(r.lastResult)
			if err != nil {
				return err
			}
			e := node.ECall(
				node.EIdent("repr", 0),
				0, 0,
				node.CallExprPositionalArgs{
					Values: node.Exprs{node.EIdent(builtinRetName, 0)},
				},
				node.NewCallExprNamedArgs(nil, nil).
					AppendFlags("indent", "indexes", "sortKeys").
					AppendS("maxDepth", node.Int(2, 0)),
			)
			runRet(e)
		}
		r.writeString(fmt.Sprintf("\n↩   %v", r.lastResult))
	}
	return nil
}

func (r *repl) setSymbolSuggestions() {
	symbols := r.eval.SymbolTable().Symbols()
	suggestions = suggestions[:initialSuggLen]

	for _, s := range symbols {
		if s.Scope != gad.ScopeBuiltin {
			suggestions = append(suggestions,
				suggest{
					text:        s.Name,
					description: s.Scope.String(),
					typ:         "symbol",
				},
			)
		}
	}
}

func (r *repl) prefix() string {
	if r.isMultiline {
		return promptPrefix2
	}
	return promptPrefix
}

func (r *repl) printInfo() {
	_, _ = fmt.Fprintln(r.out, "Copyright (c) 2020-2023 Ozan Hacıbekiroğlu")
	_, _ = fmt.Fprintln(r.out, "https://github.com/gad-lang/gad License: MIT",
		"Build:", runtime.Version(), runtime.GOOS, runtime.GOARCH)
	_, _ = fmt.Fprintln(r.out, "Write .commands to list available commands")
	_, _ = fmt.Fprintln(r.out, "Press Ctrl+D or write .exit command to exit")
	_, _ = fmt.Fprintln(r.out)
}

func (r *repl) run(history io.Reader) error {
	line := liner.NewLiner()
	defer line.Close()

	line.SetMultiLineMode(true)
	line.SetCompleter(complete)
	_, err := line.ReadHistory(history)
	if err != nil {
		err = &gad.Error{Message: "failed history read", Cause: err}
		return err
	}
	r.printInfo()

	var str string

	for err == nil {
		str, err = line.Prompt(r.prefix())
		if err != nil {
			if err == io.EOF {
				err = nil
				break
			}
			err = &gad.Error{Message: "prompt error", Cause: err}
			break
		}
		err = r.execute(str)
		if err == nil {
			if !r.isMultiline && len(str) > 0 {
				if v := strings.TrimSpace(str); len(v) > 0 {
					line.AppendHistory(v)
				}
			}
		}
	}
	return err
}

func complete(line string) (completions []string) {
	var contains []string
	for _, v := range suggestions {
		if strings.HasPrefix(v.text, line) {
			completions = append(completions, v.text)
		} else if strings.Contains(v.text, line) {
			contains = append(contains, v.text)
		}
	}
	completions = append(completions, contains...)
	return
}

func defaultSymbolTable(builtins gad.BuiltinsNameSet) *gad.SymbolTable {
	table := gad.NewSymbolTable(builtins)
	_, err := table.DefineGlobals([]string{"Gosched", "SOURCE_PATH"})
	if err != nil {
		panic(&gad.Error{Message: "global symbol define error", Cause: err})
	}
	return table
}

func DefaultModuleMap(workdir string, sourcePath *importers.PathList) *gad.ModuleMap {
	return DefaultModuleMapFor(workdir, gad.SourceKindGad, sourcePath)
}

// DefaultModuleMapFor is DefaultModuleMap for code of the given dialect: an
// import written without an extension resolves in that dialect's order (Gadx
// prefers .gadx; see gad.SourceExtensionsFor).
func DefaultModuleMapFor(workdir string, sourceType gad.SourceKind, sourcePath *importers.PathList) *gad.ModuleMap {
	mb := helper.NewModuleMapBuilder()
	mb.Safe = safe
	mb.Disabled = disabledModules
	mm := mb.Build()
	if roots := cliRoots(workdir, sourcePath); roots != nil {
		// the roots alone: the script's directory and GADPATH (gad-lang/gad#30)
		return mm.SetExtImporter(&importers.FileImporter{
			WorkDir:    workdir,
			SourceKind: sourceType,
			Roots:      roots,
			// a module's shebang (#!) a comment, as ShebangReadFile makes it
			OnRead:    func(_ string, data []byte) { importers.Shebang2Slashes(data) },
			ModuleMap: mm,
		})
	}
	return mm.SetExtImporter(&importers.FileImporter{
		WorkDir:       workdir,
		SourceKind:    sourceType,
		FileReader:    importers.ShebangReadFile,
		NameResolver:  importers.OsDirsNameResolverPtr(sourcePath),
		WriteBytecode: writeBytecode,
		ModuleMap:     mm,
	})
}

// DefaultEmbedMap wires `embed("path")` to read files from disk, resolving
// relative paths against workdir (the running script's directory).
func DefaultEmbedMap(workdir string) *gad.EmbeddedMap {
	if abs, err := filepath.Abs(workdir); err == nil {
		workdir = abs
	}
	return gad.NewEmbedMap().
		SetExtImporter(&importers.EmbeddedFileImporter{
			WorkDirs: []string{workdir},
			Roots:    cliRoots(workdir, &sourcePath),
		})
}

// unsafePaths: a script reads any file it names (--unsafe-paths), not its
// roots alone.
var unsafePaths bool

// cliRoots are the roots of a script of workdir (gad-lang/gad#30): its
// directory, then each directory of GADPATH (sourcePath) — the only files
// its imports, includes, embeds and gad.parseFile read. Nil — any file, as
// before — with --unsafe-paths, or --write-bytecode (it writes beside the
// sources: a trusted workflow of development).
func cliRoots(workdir string, sourcePath *importers.PathList) *importers.FileSystem {
	if unsafePaths || writeBytecode {
		return nil
	}
	if workdir == "" {
		workdir = "."
	}
	layers := []importers.Layer{{Name: "script", Dir: workdir}}
	if sourcePath != nil {
		for i, d := range *sourcePath {
			if d != "" {
				layers = append(layers, importers.Layer{Name: fmt.Sprintf("GADPATH[%d]", i), Dir: d})
			}
		}
	}
	// each layer opened on its own: one that fails is left out (said), the
	// others still the only roots — never every file instead (failing
	// closed: no layer, nothing read)
	var opened []importers.Layer
	for _, l := range layers {
		f, err := importers.NewFileSystem(l)
		if err != nil {
			fmt.Fprintf(os.Stderr, "gad: the root %s (%s) left out: %v\n", l.Name, l.Dir, err)
			continue
		}
		_ = f.Close()
		opened = append(opened, l)
	}
	roots, err := importers.NewFileSystem(opened...)
	if err != nil {
		return &importers.FileSystem{}
	}
	return roots
}

// rootsReadFile is the RunOpts.ReadFile of the roots of a script of workdir
// (gad.parseFile: a relative path from workdir); nil when it reads any
// file.
func rootsReadFile(workdir string, sourcePath *importers.PathList) func(string) ([]byte, error) {
	roots := cliRoots(workdir, sourcePath)
	if roots == nil {
		return nil
	}
	if abs, err := filepath.Abs(workdir); err == nil {
		workdir = abs
	}
	return func(p string) ([]byte, error) {
		if !filepath.IsAbs(p) {
			p = filepath.Join(workdir, p)
		}
		return roots.ReadAbs(p)
	}
}

func humanFriendlySize(b uint64) string {
	if b < 1024 {
		return fmt.Sprint(strconv.FormatUint(b, 10), " bytes")
	}

	if b >= 1024 && b < 1024*1024 {
		return fmt.Sprint(strconv.FormatFloat(
			float64(b)/1024, 'f', 1, 64), " KiB")
	}

	return fmt.Sprint(strconv.FormatFloat(
		float64(b)/1024/1024, 'f', 1, 64), " MiB")
}

func initSuggestions() {
	suggestions = []suggest{
		// Commands
		{text: ".commands", description: "Print REPL commands"},
		{text: ".builtins", description: "Print Builtins"},
		{text: ".keywords", description: "Print Keywords"},
		{text: ".bytecode", description: "Print Bytecode"},
		{text: ".locals", description: "Print Locals"},
		{text: ".locals+", description: "Print Locals (verbose)"},
		{text: ".globals", description: "Print Globals"},
		{text: ".globals+", description: "Print Globals (verbose)"},
		{text: ".return", description: "Print Last Return Result"},
		{text: ".return+", description: "Print Last Return Result (verbose)"},
		{text: ".modules_cache", description: "Print Modules Cache"},
		{text: ".memory_stats", description: "Print Memory Stats"},
		{text: ".gc", description: "Run Garbage Collector"},
		{text: ".symbols", description: "Print Symbols"},
		{text: ".symbols+", description: "Print Symbols (verbose)"},
		{text: ".reset", description: "Reset"},
		{text: ".exit", description: "Exit"},
	}

	// add builtins to suggestions
	for k, id := range gad.BuiltinsMap {
		var desc string
		o := gad.BuiltinObjects[id]
		switch o.(type) {
		case *gad.BuiltinFunction:
			desc = "Builtin Function"
		case *gad.BuiltinObjType:
			desc = "Builtin Object Type"
		case *gad.Error:
			desc = "Builtin Error"
		default:
			desc = "Builtin"
		}
		suggestions = append(suggestions,
			suggest{
				text:        k,
				description: desc,
				typ:         "builtin",
			},
		)
	}

	// add keywords to suggestions
	for tok := token.GroupKeywordBegin + 1; tok.IsKeyword(); tok++ {
		s := tok.String()
		suggestions = append(suggestions, suggest{
			text: s,
			typ:  "keyword",
		})
	}
	initialSuggLen = len(suggestions)
}

func parseFlags(
	flagset *flag.FlagSet,
	args []string,
) (filePath string, timeout time.Duration, params []string, err error) {
	rf := registerRunFlags(flagset)

	flagset.Usage = func() {
		_, _ = fmt.Fprint(flagset.Output(),
			"Usage: gad [flags] [SCRIPT_FILE [ARGS...]]\n\n",
			"If script file is not provided, REPL terminal application is started.\n\n",
			"If script file is provided, pass named params with '--NAME=VALUE' named flags '--NAME'.\n",
			"  Script example for join arguments:\n\n",
			"    // usages: 1) SCRIPT.gad a b c (result: a,b,c)\n",
			"    //         2) SCRIPT.gad a b c --sep + (result: a+b+c)\n",
			"    //         3) SCRIPT.gad a b c --ln (result: a,b,c\\n)\n",
			"    //         4) SCRIPT.gad a b c --sep + --ln (result: a+b+c\\n)\n",
			"    param (*args, sep=\",\", ln=no)\n",
			"    if !args { return }\n    for _, arg in args[:-1] { print(arg, sep) }\n    print(args[-1])\n    if ln { println() }\n\n",
			"Use - to read from stdin\n\n",
			"\nFlags:\n",
		)
		flagset.PrintDefaults()
	}

	if err = flagset.Parse(args); err != nil {
		return
	}

	filePath, params = rf.apply(flagset)
	timeout = rf.timeout
	if filePath != "" && filePath != "-" {
		_, err = os.Stat(filePath)
		if os.IsNotExist(err) && rf.module {
			for _, p := range sourcePath {
				if _, err2 := os.Stat(p); err2 == nil {
					filePath = filepath.Join(p, filePath)
					break
				}
			}
		}
	}
	return
}

// runFlags holds the flag values shared by the legacy entry point and the
// `run` subcommand.
type runFlags struct {
	trace    string
	disabled string
	module   bool
	timeout  time.Duration
}

// registerRunFlags registers the script-execution flags on flagset and returns
// a runFlags holding their parsed values (valid after flagset.Parse).
func registerRunFlags(flagset *flag.FlagSet) *runFlags {
	rf := &runFlags{}
	flagset.StringVar(&rf.trace, "trace", "",
		`Comma separated units: -trace parser,optimizer,compiler`)
	flagset.BoolVar(&noOptimizer, "no-optimizer", false, `Disable optimization`)
	flagset.BoolVar(&safe, "safe", false, `Disable al external acess modules: "http", "os" and "filepath"`)
	flagset.BoolVar(&unsafePaths, "unsafe-paths", false,
		`Read any file the script names — an absolute path, "../" above the script's directory and GADPATH, a symbolic link out of them (by default the roots: those directories alone)`)
	flagset.BoolVar(&writeBytecode, "write-bytecode", false,
		`Compile each module imported from a .gad file on its own and write it beside it as .gadb (linked, not compiled again, while not older than the source)`)
	flagset.BoolVar(&rf.module, "module", false, `if SCRIPT_FILE does not exists, check exists in GADPATH`)
	flagset.StringVar(&rf.disabled, "disabled-modules", "", `Disable external acess modules by comma separated units: -disabled-modules http,os`)
	flagset.DurationVar(&rf.timeout, "timeout", 0,
		"Program timeout. It is applicable if a script file is provided and "+
			"must be non-zero duration")
	flagset.BoolVar(&templateMode, "template", false,
		"Run the input as a template/mixed file (enables ParseMixed + ScanMixed, "+
			"config directives disabled)")
	flagset.StringVar(&templateStartDelim, "template-start-delimiter", "",
		"Template code-block start delimiter (default \"{%\"); implies --template")
	flagset.StringVar(&templateEndDelim, "template-end-delimiter", "",
		"Template code-block end delimiter (default \"%}\"); implies --template")
	flagset.StringVar(&tagEncode, "tag-encode", "",
		"For a .gadx entrypoint, encode the returned tag as json|yaml instead of "+
			"rendering it as HTML")
	return rf
}

// apply processes the parsed runFlags: it populates the disabled-modules set,
// enables tracing, and resolves the script path and trailing params from the
// remaining positional arguments.
func (rf *runFlags) apply(flagset *flag.FlagSet) (filePath string, params []string) {
	disabledModules = map[string]bool{}
	for _, v := range strings.Split(rf.disabled, ",") {
		if v = strings.TrimSpace(v); v != "" {
			disabledModules[v] = true
		}
	}

	if rf.trace != "" {
		traceEnabled = true
		trace := "," + rf.trace + ","
		traceParser = strings.Contains(trace, ",parser,")
		traceOptimizer = strings.Contains(trace, ",optimizer,")
		traceCompiler = strings.Contains(trace, ",compiler,")
	}

	if flagset.NArg() < 1 {
		return
	}
	filePath = flagset.Arg(0)
	params = flagset.Args()[1:]
	return
}

type Script struct {
	ctx        context.Context
	modulePath string
	workdir    string
	script     []byte
	traceOut   io.Writer
	args       []string
	sourcePath *importers.PathList
	builtins   *gad.StaticBuiltins
	// env is the workspace environment table (process env extended by the
	// `.gad.yaml` `env` section) exposed to the script via the `env` keyword.
	env *gad.Env
	// tagEncode, when set ("json"/"yaml"), encodes a gadx entrypoint's returned
	// tag as JSON/YAML instead of rendering it as HTML.
	tagEncode string
}

func newScript(builtins *gad.StaticBuiltins, ctx context.Context, modulePath string, workdir string, script []byte, traceOut io.Writer) *Script {
	return &Script{ctx: ctx, modulePath: modulePath, workdir: workdir, script: script, traceOut: traceOut, sourcePath: &sourcePath, builtins: builtins}
}

// dropFirstOptionsTerminator removes the first bare "--" (the options
// terminator that separates gad's own flags from the script argv) from args,
// leaving the rest verbatim. Used for a main module's raw argv (see
// gad.ModuleRawArgv).
func dropFirstOptionsTerminator(args []string) []string {
	for i, a := range args {
		if a == "--" {
			out := make([]string, 0, len(args)-1)
			out = append(out, args[:i]...)
			out = append(out, args[i+1:]...)
			return out
		}
	}
	return args
}

func (s *Script) execute() error {
	opts := gad.CompileOptions{
		CompilerOptions: gad.DefaultCompilerOptions,
	}
	opts.ModuleMap = DefaultModuleMapFor(s.workdir, gad.SourceKindForExt(s.modulePath), s.sourcePath)
	opts.EmbededdMap = DefaultEmbedMap(s.workdir)

	// `.gadt` files are templates by convention.
	if strings.HasSuffix(s.modulePath, ".gadt") {
		templateMode = true
	}

	// Template/mixed mode: parse the whole input as a template with the
	// configured (or default) delimiters; the `# gad: …` config directives are
	// disabled since the file is template content from the first byte.
	if templateMode || templateStartDelim != "" || templateEndDelim != "" {
		loadTemplateConfig(s.workdir)
		opts.ParserOptions.Mode |= parser.ParseMixed
		opts.ScannerOptions.Mode |= parser.ScanMixed | parser.ScanConfigDisabled
		delim := parser.DefaultMixedDelimiter
		if templateStartDelim != "" {
			delim.Start = []rune(templateStartDelim)
		}
		if templateEndDelim != "" {
			delim.End = []rune(templateEndDelim)
		}
		opts.ScannerOptions.MixedDelimiter = delim
	}

	module := gad.NewModuleSpecFromName(s.modulePath, func(ms *gad.ModuleSpec) {
		ms.ModuleInfo.URL = s.modulePath
		ms.Flags |= gad.ModuleMain // a CLI-run script is the entry (main) module
	})

	if traceEnabled {
		opts.Trace = s.traceOut
		opts.TraceParser = traceParser
		opts.TraceCompiler = traceCompiler
		opts.TraceOptimizer = traceOptimizer
	}

	// A .gadx ModuleFile selects gad's native Gadx front-end; nested .gadx
	// imports resolve natively via the default file importer.
	if isGadxFile(s.modulePath) {
		opts.CompilerOptions.ModuleFile = s.modulePath
	}
	res, err := gad.CompileModule(defaultSymbolTable(s.builtins.Builtins().NameSet), module, s.script, opts)
	if err != nil {
		return err
	}
	printCompileWarnings(os.Stderr, res.Warnings)
	bc := res.Bytecode

	var (
		args      gad.Array
		namedArgs gad.Dict
	)
	if module.IsRawArgv() {
		// `param (*argv)`: pass every CLI argument straight through, unparsed,
		// with argv[0] = the module path used to invoke it (e.g. the "a/b/script.gad"
		// of `gad a/b/script.gad`). No `--name=value` parsing, no named args.
		raw := s.args
		if module.IsMain() {
			// A main module drops the first bare `--` options terminator (it just
			// separates gad's own flags from the script argv); everything else is
			// passed through verbatim.
			raw = dropFirstOptionsTerminator(raw)
		}
		args = make(gad.Array, 0, len(raw)+1)
		args = append(args, gad.Str(s.modulePath))
		for _, a := range raw {
			args = append(args, gad.Str(a))
		}
	} else {
		// Parse the trailing CLI args into positional + named values for the
		// script's `param (…)`, with typed coercion (see gad.ParseArgs).
		args, namedArgs = gad.ParseArgs(s.args)

		if requiredParams := bc.Main.Params.RequiredCount(); requiredParams > 0 {
			if len(args) < requiredParams {
				return gad.ErrWrongNumArguments.NewError(fmt.Sprintf("want=%d got=%d", requiredParams, len(s.args)))
			}
		}

		if len(namedArgs) > 0 && !bc.Main.NamedParams.Variadic() {
			np := bc.Main.NamedParams.ToMap()
			for name := range namedArgs {
				if np[name] == nil {
					return gad.ErrUnexpectedNamedArg.NewError(name)
				}
			}
		}
	}

	vm := gad.NewVM(s.builtins, bc).SetRecover(true)

	done := make(chan struct{})

	var ret gad.Object
	go func() {
		defer close(done)
		ret, err = vm.RunOpts(&gad.RunOpts{
			Globals:   scriptGlobals,
			Args:      gad.Args{args},
			NamedArgs: gad.NewNamedArgs(gad.MustConvertToKeyValueArray(nil, namedArgs)),
			Env:       s.env,
			ReadFile:  rootsReadFile(s.workdir, s.sourcePath),
		})
	}()

	select {
	case <-done:
	case <-s.ctx.Done():
		vm.Abort()
		<-done
		if err == nil {
			err = s.ctx.Err()
		}
	}
	if err != nil {
		return err
	}

	// A gadx entrypoint returns its rendered tree as a gadx.Element. Render it to
	// stdout as HTML (default), or encode it as JSON/YAML when --tag-encode is set.
	if el, ok := ret.(gadx.Element); ok {
		if s.tagEncode != "" {
			out, eerr := gadx.EncodeElement(el, s.tagEncode)
			if eerr != nil {
				return eerr
			}
			_, err = os.Stdout.Write(out)
		} else {
			_, err = el.WriteTo(vm, os.Stdout)
		}
	}
	return err
}

func hasMode(f *os.File, m os.FileMode) bool {
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&m == m
}

func hasInputRedirection() bool {
	info, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeNamedPipe == os.ModeNamedPipe ||
		info.Size() > 0
}

func setTerminalTitle(title string) {
	if runtime.GOOS == "windows" {
		return
	}

	titleBytes := bytes.ReplaceAll([]byte(title), []byte{0x13}, []byte{})
	titleBytes = bytes.ReplaceAll(titleBytes, []byte{0x07}, []byte{})

	_, _ = os.Stdout.Write([]byte{0x1b, ']', '2', ';'})
	_, _ = os.Stdout.Write(titleBytes)
	_, _ = os.Stdout.Write([]byte{0x07})
}

func main() {
	args := os.Args[1:]

	// Subcommands are dispatched through command-context; a bare invocation
	// (REPL, `gad FILE ...`, stdin) keeps the legacy behavior so existing usage
	// and scripts are unaffected. `help`/`--help` are handled by command-context
	// during Parse, so they route through here too.
	root := buildRootCommand()
	if len(args) > 0 && (root.IsSub(args[0]) || args[0] == "help" || args[0] == "--help") {
		ctx, err := root.Parse(&cc.CommandContext{
			InputArgs: args,
			Context:   context.Background(),
		})
		checkErr(err, nil)
		if err := ctx.Run(); err != nil {
			var ee *exitError
			if errors.As(err, &ee) {
				os.Exit(ee.code) // errors already reported to stderr
			}
			checkErr(err, nil)
		}
		return
	}

	filePath, timeout, params, err := parseFlags(flag.CommandLine, args)
	checkErr(err, nil)
	runScriptOrREPL(context.Background(), filePath, timeout, params)
}

// runScriptOrREPL runs the resolved script (or stdin), or starts the REPL when
// no script is provided. It is the legacy `gad [flags] [FILE [ARGS...]]`
// behavior, shared by the bare invocation and the `run` subcommand.
func runScriptOrREPL(parent context.Context, filePath string, timeout time.Duration, args []string) {
	var err error
	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	if len(filePath) == 0 && hasInputRedirection() {
		filePath = "-"
	}

	if len(filePath) > 0 {
		if timeout > 0 {
			ctx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}

		var (
			modulePath = filePath
			workdir    = "."
			script     []byte
		)
		if filePath == "-" {
			modulePath = "(stdin)"
			script, err = io.ReadAll(os.Stdin)
		} else {
			workdir = filepath.Dir(filePath)
			var r io.Reader
			r, err = os.Open(filePath)
			checkErr(err, cancel)
			script, err = io.ReadAll(r)
		}

		importers.Shebang2Slashes(script)

		checkErr(err, cancel)
		// Workspace environment: process env extended by the `.gad.yaml` `env`
		// section. A GADPATH entry there (fully expanded) becomes the module
		// search path.
		wsEnv := loadWorkspaceEnv(workdir)
		if gp := gadPathFromEnv(wsEnv); gp != nil {
			sourcePath = importers.PathList(gp)
		}
		s := newScript(gadxBuiltins(modulePath).Build(), ctx, modulePath, workdir, script, os.Stdout)
		s.args = args
		s.env = wsEnv
		s.tagEncode = tagEncode
		err = s.execute()
		checkErr(err, cancel)
		return
	}

	if !hasMode(os.Stdout, os.ModeCharDevice) {
		_, _ = fmt.Fprintln(os.Stderr, "not a terminal")
		os.Exit(1)
	}

	initSuggestions()
	setTerminalTitle(title)

	const history = "a := 1\n" +
		"sum := func(...a) { total := 0; for v in a { total += v }; return total }\n" +
		"func(a, b){ return a*b }(2, 3)\n" +
		"println(\"\")\n" +
		"var (x, y, z); if x { y } else { z }\n" +
		"var (x, y, z); x ? y : z\n" +
		"for i := 0; i < 3; i++ { }\n" +
		"m := {}; for k,v in m { printf(\"%s:%v\\n\", k, v) }\n" +
		"try { } catch err { } finally { }\n"

L:
	for {
		hist := strings.NewReader(history)

		err = newREPL(ctx, os.Stdout).run(hist)
		if err != nil {
			switch err {
			case errReset:
				continue
			case errExit:
				break L
			}
			checkErr(err, cancel)
		}
		break
	}
}

func checkErr(err error, fn func()) {
	if err == nil {
		return
	}

	defer os.Exit(1)
	_, _ = fmt.Fprintf(os.Stderr, "%+v\n", err)
	if fn != nil {
		fn()
	}
}
