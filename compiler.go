// Copyright (c) 2020-2023 Ozan Hacıbekiroğlu.
// Use of this source code is governed by a MIT License
// that can be found in the LICENSE file.

package gad

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/gad-lang/gad/parser"
	"github.com/gad-lang/gad/parser/ast"
	"github.com/gad-lang/gad/parser/node"
	"github.com/gad-lang/gad/parser/source"
	"github.com/gad-lang/gad/repr"
	"github.com/gad-lang/gad/token"
)

const (
	MainName = parser.MainName
)

var (
	// DefaultCompilerOptions holds default Compiler options.
	DefaultCompilerOptions = CompilerOptions{
		OptimizerMaxCycle: 100,
		OptimizeConst:     true,
		OptimizeExpr:      true,
	}

	DefaultCompileOptions = CompileOptions{
		CompilerOptions: DefaultCompilerOptions,
	}
	// TraceCompilerOptions holds Compiler options to print trace output
	// to stdout for Parser, Optimizer, Compiler.
	TraceCompilerOptions = CompilerOptions{
		Trace:             os.Stdout,
		TraceParser:       true,
		TraceCompiler:     true,
		TraceOptimizer:    true,
		OptimizerMaxCycle: 1<<8 - 1,
		OptimizeConst:     true,
		OptimizeExpr:      true,
	}
)

// errSkip is a sentinel error for compiler.
var errSkip = errors.New("skip")

// constantsPools numbers the pools of constants (NewConstantsPool).
var constantsPools atomic.Uint64

// NewConstantsPool is a new pool of constants (CompilerOptions.ConstantsPool):
// the programs compiled in it may call one another's functions.
func NewConstantsPool() uint64 { return constantsPools.Add(1) }

type (
	CompileStack []ast.Node

	// Compiler compiles the AST into a bytecode.
	Compiler struct {
		// constsPool is the pool of its constants (Bytecode.Pool)
		constsPool   uint64
		parent       *Compiler
		file         *source.File
		constants    []Object
		constsCache  map[Object]int
		cfuncCache   map[uint32][]int
		symbolTable  *SymbolTable
		instructions []byte
		sourceMap    map[int]int
		embeddedMap  *EmbeddedMap
		// embeddedStore embeddeds represents map of name and constant index
		embeddedStore map[string]int
		moduleMap     *ModuleMap
		moduleStore   *moduleStore
		module        *ModuleSpec
		variadic      bool
		// checkReturn: the function being compiled declares one return type,
		// checked by each of its returns (OpCheckReturn)
		checkReturn    bool
		varNamedParams bool
		loops          []*loopStmts
		loopIndex      int
		// matchExprs is the stack of enclosing expression-context matches (see
		// enterMatchExpr): while one is active, a `return` inside a block arm yields
		// the match's value instead of returning from the function. Empty in
		// statement-context matches and reset in forked function bodies.
		matchExprs    []*matchExprCtx
		tryCatchIndex int
		iotaVal       int
		// exampleScopes counts the scopes examples opened (compileExample)
		exampleScopes int
		// indexOwners: what `end` is the last index of, the innermost last
		// (compileIndexEnd)
		indexOwners        []node.Expr
		opts               CompileOptions
		trace              io.Writer
		stack              CompileStack
		selectorStack      [][][]func()
		fallbackDepth      int // render/reparse fallback recursion guard
		anonymousFuncIndex uint
		// ifaceSpread counts the `**Expr` items of an interface being compiled:
		// a func header written in one may take a `@self` param, as one in
		// `funcs { … }` does.
		ifaceSpread int
		// hoist are the consts of the statement list being compiled, visible
		// in the whole list (compiler_hoist.go); nil when it has none.
		hoist           *hoistScope
		funcHeaderIndex uint
		// varName is the variable the function header compiled next is of
		// (`Rows := <(…)>`): its name, as a type
		varName              string
		methodInterfaceIndex uint
		interfaceIndex       uint
		enumIndex            uint
		// enums are the symbols an `enum` statement of this compiler bound,
		// with their enum (enumOf): `Enum.Member` is then a constant.
		enums map[*Symbol]*Enum
		// enumBuilt is the enum compileEnumExpr made last, at compile time;
		// nil when it is built where it is declared.
		enumBuilt *Enum
		// warnings collects non-fatal compiler diagnostics. Forks funnel into the
		// root compiler (see warnf), so the root holds every module's warnings.
		warnings []*CompilerWarning
		// pendingExports accumulates a (non-main) module's `export` entries; they
		// are emitted once as a single dict + OpExtendModule after the last export
		// statement (see compileFileStmts / flushExports).
		pendingExports []*node.DictElementLit
		// pendingConstExports accumulates the `export const` entries; they are
		// emitted as a separate dict + OpExtendModuleConst so the runtime declares
		// them as read-only module constants (see flushExports).
		pendingConstExports []*node.DictElementLit
		// typeParams maps the type-parameter names of the signature currently being
		// compiled to their constraint type expressions. A parameter/return type
		// naming a type parameter is substituted by these constraints (see
		// typeExprSymbols). Set for the duration of one signature's type
		// resolution and restored afterwards.
		typeParams map[string][]*node.TypeExpr
		// typeParamCells maps the type parameters of the functions being
		// compiled to the hidden locals holding their types (issue #23): a
		// parameter's type, or the body, naming T reads its cell
		typeParamCells map[string]string
		// typeDeps collects, while the signature of a generic function is
		// compiled, the types it computes from its type parameters
		// (`DictType[K, V]`): each recomputed when the function is bound
		typeDeps *typeDepsState
		// includeActive tracks the source URLs currently being compiled inline via
		// `include`, so a cyclic include (a file that includes itself, directly or
		// transitively) is reported instead of recursing forever.
		includeActive map[string]bool
	}

	// CompilerOptions represents customizable options for Compile().
	CompilerOptions struct {
		Context     context.Context
		EmbededdMap *EmbeddedMap
		ModuleMap   *ModuleMap
		ModuleFile  string
		Constants   []Object
		// ConstantsPool is the pool of constants Constants continue (a
		// Bytecode's Pool: a Session's programs share one); 0 with no
		// Constants, a new pool — its functions called by a program of
		// another pool an error (ErrForeignFunction), never constants read
		// of the wrong pool; 0 with Constants, a pool not known (not checked)
		ConstantsPool       uint64
		Trace               io.Writer
		TraceParser         bool
		TraceCompiler       bool
		TraceOptimizer      bool
		OptimizerMaxCycle   int
		OptimizeConst       bool
		OptimizeExpr        bool
		MixedWriteFunction  node.Expr
		MixedExprToTextFunc node.Expr
		// Checks compiles the inline checks, `= EXPR` and `<<< text` (issue
		// #22): on for a test, an example, a doc fence; off, they compile to
		// nothing.
		Checks        bool
		FallbackFunc  func(c *Compiler, nd ast.Node) error
		embeddedStore map[string]int
		moduleStore   *moduleStore
		constsCache   map[Object]int
	}

	// CompilerError represents a compiler error.
	CompilerError struct {
		FileSet *source.FileSet
		Node    ast.Node
		Err     error
	}

	// storeItem represents indexes of a single module.
	storeItem struct {
		typ        int
		storeIndex int
		*ModuleSpec
	}

	// moduleStore represents modules indexes and total count that are defined
	// while compiling.
	moduleStore struct {
		count int
		store map[string]*storeItem
		items []*storeItem
	}

	// loopStmts represents a loopStmts construct that the compiler uses to
	// track the current loopStmts.
	loopStmts struct {
		continues         []int
		breaks            []int
		lastTryCatchIndex int
	}

	// matchExprCtx tracks an expression-context match while its arms are
	// compiled, so a `return <expr>` inside a block arm yields the match's value:
	// it collects the jump positions to patch to the match's end, and remembers
	// the try/catch nesting at entry so a yield across a try runs its finalizer.
	matchExprCtx struct {
		yields            []int
		lastTryCatchIndex int
	}
)

func (s CompileStack) Up(n int) ast.Node {
	if len(s) < n {
		return nil
	}
	return s[len(s)-n]
}

func (e *CompilerError) Error() string {
	filePos := e.FileSet.Position(e.Node.Pos())
	return fmt.Sprintf("Compile Error: %s\n\tat %s", e.Err.Error(), filePos)
}

func (e *CompilerError) Format(f fmt.State, verb rune) {
	switch verb {
	case 's':
		fmt.Fprint(f, e.Error())
	case 'v':
		pos := e.FileSet.Position(e.Node.Pos())
		if f.Flag('+') && pos.File != nil {
			var (
				up, _   = f.Width()
				down, _ = f.Precision()
			)

			fmt.Fprintln(f, e.Error())
			pos.File.Data.TraceLines(f, pos.Line, pos.Column, up, down)
		} else {
			f.Write([]byte(e.Error()))
		}
	}
}

func (e *CompilerError) Unwrap() error {
	return e.Err
}

// CompilerWarning is a non-fatal diagnostic emitted by the Compiler. It mirrors
// CompilerError (source position via Node + a wrapped detail error) but never
// aborts compilation: warnings are collected and surfaced to the caller (via
// CompileResult.Warnings and Compiler.Warnings), e.g. so the CLI/IDE can print
// them to STDERR.
type CompilerWarning struct {
	FileSet *source.FileSet
	Node    ast.Node
	Err     error
}

// Pos returns the source position the warning anchors to.
func (w *CompilerWarning) Pos() source.Pos { return w.Node.Pos() }

func (w *CompilerWarning) Error() string {
	filePos := w.FileSet.Position(w.Node.Pos())
	return fmt.Sprintf("Compile Warning: %s\n\tat %s", w.Err.Error(), filePos)
}

func (w *CompilerWarning) Format(f fmt.State, verb rune) {
	switch verb {
	case 's':
		fmt.Fprint(f, w.Error())
	case 'v':
		pos := w.FileSet.Position(w.Node.Pos())
		if f.Flag('+') && pos.File != nil {
			var (
				up, _   = f.Width()
				down, _ = f.Precision()
			)

			fmt.Fprintln(f, w.Error())
			pos.File.Data.TraceLines(f, pos.Line, pos.Column, up, down)
		} else {
			f.Write([]byte(w.Error()))
		}
	}
}

func (w *CompilerWarning) Unwrap() error {
	return w.Err
}

// CompileResult bundles the outputs of a compilation: the parsed File, the
// compiled Bytecode, and any non-fatal compiler Warnings. It is returned by
// Compile, CompileModule and CompileFile so callers receive warnings alongside
// the bytecode without a separate channel.
type CompileResult struct {
	File     *parser.File
	Bytecode *Bytecode
	Warnings []*CompilerWarning
}

// BC returns r.Bytecode, or nil when r is nil, so callers can read the bytecode
// right after a compile that may have failed without a separate nil check.
func (r *CompileResult) BC() *Bytecode {
	if r == nil {
		return nil
	}
	return r.Bytecode
}

// NewCompiler creates a new Compiler object.
func NewCompiler(st *SymbolTable, module *ModuleSpec, file *source.File, opts CompileOptions) *Compiler {
	if opts.constsCache == nil {
		opts.constsCache = make(map[Object]int)
		for i := range opts.Constants {
			switch opts.Constants[i].(type) {
			case Int, Uint, Str, Bool, Flag, Float, Char, *NilType:
				opts.constsCache[opts.Constants[i]] = i
			}
		}
	}

	if opts.moduleStore == nil {
		opts.moduleStore = newModuleStore()
	}

	if opts.embeddedStore == nil {
		opts.embeddedStore = newEmbeddedStore()
	}

	var trace io.Writer
	if opts.TraceCompiler {
		trace = opts.Trace
	}

	pool := opts.ConstantsPool
	if pool == 0 && len(opts.Constants) == 0 {
		pool = NewConstantsPool()
	}

	c := &Compiler{
		constsPool:    pool,
		file:          file,
		constants:     opts.Constants,
		constsCache:   opts.constsCache,
		cfuncCache:    make(map[uint32][]int),
		symbolTable:   st,
		sourceMap:     make(map[int]int),
		embeddedMap:   opts.EmbededdMap,
		embeddedStore: opts.embeddedStore,
		moduleMap:     opts.ModuleMap,
		moduleStore:   opts.moduleStore,
		loopIndex:     -1,
		tryCatchIndex: -1,
		iotaVal:       -1,
		opts:          opts,
		trace:         trace,
		module:        module,
	}
	if module != nil {
		if c.moduleStore.count == 0 {
			c.defineModule(module)
		}
	}
	return c
}

type CompileOptions struct {
	CompilerOptions
	ParserOptions  parser.ParserOptions
	ScannerOptions parser.ScannerOptions
}

// Compile compiles given script as the main module, returning a CompileResult
// (parsed File, Bytecode and any compiler Warnings) and an error.
func Compile(st *SymbolTable, script []byte, opts CompileOptions) (*CompileResult, error) {
	return CompileModule(st, &ModuleSpec{ModuleInfo: ModuleInfo{Name: MainName}, Flags: ModuleMain}, script, opts)
}

// CompileModule compiles given module script, returning a CompileResult (parsed
// File, Bytecode and any compiler Warnings) and an error.
func CompileModule(st *SymbolTable, module *ModuleSpec, script []byte, opts CompileOptions) (*CompileResult, error) {
	fileSet := source.NewFileSet()

	// A .gadx ModuleFile selects the Gadx front-end (see below); the compiler is
	// always Gadx-capable, so the dialect is chosen by extension rather than an
	// explicit option.
	gadx := filepath.Ext(opts.ModuleFile) == ".gadx"

	// Gadx source positions read best when the file carries the template's own
	// path; use ModuleFile as the source name (the module itself keeps its spec
	// name, e.g. the main module).
	srcName := module.Name
	if gadx {
		srcName = opts.ModuleFile
	}
	srcFile := fileSet.AppendFileData(srcName, script)
	if opts.TraceParser && opts.ParserOptions.Trace == nil {
		opts.ParserOptions.Trace = opts.Trace
	}

	var (
		pf  *parser.File
		err error
	)

	// Gadx (.gadx) templates are parsed with the Gadx front-end and lowered to
	// Gad statements, then compiled through the Gadx fallback (compiler_gadx.go).
	if gadx {
		pf, err = parseGadxFile(srcFile)
		if err != nil {
			return nil, err
		}
		// CompileFile installs gadxCompileFallback by default when FallbackFunc is nil.
		return CompileFile(st, module, pf, opts)
	}

	p := parser.NewParserWithOptions(srcFile, &opts.ParserOptions, &opts.ScannerOptions)
	pf, err = p.ParseFile()
	if err != nil {
		return nil, err
	}

	return CompileFile(st, module, pf, opts)
}

// CompileModuleKind compiles script as module, parsed in the dialect kind —
// plain Gad, a .gadt template, a .gadx template — as an import of such a file
// is: what a module compiled on its own (encoder.CompileModuleKind, `.gadb`)
// is compiled with.
func CompileModuleKind(st *SymbolTable, module *ModuleSpec, script []byte, kind SourceKind, opts CompileOptions) (*CompileResult, error) {
	fileSet := source.NewFileSet()
	srcFile := fileSet.AppendFileData(module.Name, script)
	var trace io.Writer
	if opts.TraceParser {
		trace = opts.Trace
	}
	pf, err := parseSourceFile(srcFile, kind, trace)
	if err != nil {
		return nil, err
	}
	return CompileFile(st, module, pf, opts)
}

// CompileFile compiles given module file, returning a CompileResult (the input
// File, the Bytecode and any compiler Warnings) and an error.
func CompileFile(st *SymbolTable, module *ModuleSpec, pf *parser.File, opts CompileOptions) (*CompileResult, error) {
	// Always enable Gadx node lowering: even a plain-Gad compilation may carry
	// Gadx nodes (e.g. an imported .gadx module lowered into it), so the Gadx
	// fallback is installed by default when the caller has not supplied one. It
	// only fires for nodes the Gad compiler does not handle natively, so plain
	// Gad sources are unaffected.
	if opts.FallbackFunc == nil {
		opts.FallbackFunc = gadxCompileFallback
	}
	compiler := NewCompiler(st, module, pf.InputFile, opts)
	compiler.SetGlobalSymbolsIndex()

	if opts.OptimizeConst || opts.OptimizeExpr {
		err := compiler.optimize(pf)
		if err != nil && err != errSkip {
			return nil, err
		}
	}

	if err := compiler.compileFileStmts(pf.Stmts); err != nil {
		return nil, err
	}

	bc := compiler.Bytecode()
	bc.Main.FuncName = "#main"
	if bc.Main.NumLocals > 256 {
		return nil, ErrSymbolLimit
	}
	// A module whose params are a lone variadic `param (*argv)` (one variadic
	// positional param, no named params) gets the ModuleRawArgv flag: its args
	// are passed straight through (see ModuleRawArgv). Independent of ModuleMain.
	if bc.Main.Params.Len() == 1 && bc.Main.Params.Variadic() && bc.Main.NamedParams.Len() == 0 {
		module.Flags |= ModuleRawArgv
	}
	return &CompileResult{File: pf, Bytecode: bc, Warnings: compiler.Warnings()}, nil
}

func (c *Compiler) Options() *CompileOptions {
	return &c.opts
}

// SetGlobalSymbolsIndex sets index of a global symbol. This is only required
// when a global symbol is defined in SymbolTable and provided to compiler.
// Otherwise, caller needs to append the constant to Constants, set the symbol
// index and provide it to the Compiler. This should be called before
// Compiler.Compile call.
func (c *Compiler) SetGlobalSymbolsIndex() {
	symbols := c.symbolTable.Symbols()
	for _, s := range symbols {
		if s.Scope == ScopeGlobal && s.Index == -1 {
			s.Index = c.addConstant(Str(s.Name))
		}
	}
}

// localNames returns debug names for the current function's local slots
// (index -> name), sourced from the function-scope symbol table. Slots without
// a name in this scope (e.g. defined in nested blocks) are left empty.
func (c *Compiler) localNames() []string {
	n := c.symbolTable.maxDefinition
	if n <= 0 {
		return nil
	}
	names := make([]string, n)
	// Names recorded at definition time cover locals from nested blocks too.
	for idx, name := range c.symbolTable.LocalNames() {
		if idx >= 0 && idx < n {
			names[idx] = name
		}
	}
	// Overlay the current function scope's symbols (params + function-level).
	for _, s := range c.symbolTable.Symbols() {
		if s.Scope == ScopeLocal && s.Index >= 0 && s.Index < n && names[s.Index] == "" {
			names[s.Index] = s.Name
		}
	}
	return names
}

// optimize runs the Optimizer and returns Optimizer object and error from Optimizer.
// Note:If optimizer cannot run for some reason, a nil optimizer and errSkip
// error will be returned.
func (c *Compiler) optimize(file *parser.File) error {
	if c.opts.OptimizerMaxCycle < 1 {
		return errSkip
	}

	spec := NewModuleSpecFromName(c.module.Name)
	spec.URL = c.module.URL
	// Carry the flags so compile-time folding of @main (OpIsMain) sees the real
	// module attributes (e.g. ModuleMain); otherwise @main would fold to false.
	spec.Flags = c.module.Flags

	optim := NewOptimizer(file, spec, c.symbolTable, c.opts.CompilerOptions)

	if err := optim.Optimize(); err != nil {
		return err
	}

	c.opts.OptimizerMaxCycle -= optim.Total()
	return nil
}

func (c *Compiler) newAnonymousFuncName() string {
	c.anonymousFuncIndex++
	return fmt.Sprintf("#%d", c.anonymousFuncIndex)
}

// newFuncHeaderName returns an incremented name for an anonymous func-header
// value, e.g. `fh#1`, mirroring newAnonymousFuncName.
func (c *Compiler) newFuncHeaderName() string {
	c.funcHeaderIndex++
	return fmt.Sprintf("fh#%d", c.funcHeaderIndex)
}

// newMethodInterfaceName returns an incremented name for an anonymous `meti`
// value, e.g. `meti#1`, mirroring newFuncHeaderName.
func (c *Compiler) newMethodInterfaceName() string {
	c.methodInterfaceIndex++
	return fmt.Sprintf("meti#%d", c.methodInterfaceIndex)
}

// newInterfaceName returns an incremented name for an anonymous `interface`
// value, e.g. `ifaces#1`, mirroring newFuncHeaderName.
func (c *Compiler) newInterfaceName() string {
	c.interfaceIndex++
	return fmt.Sprintf("ifaces#%d", c.interfaceIndex)
}

// newEnumName returns an incremented name for an anonymous `enum` written where
// a type goes, e.g. `enums#1`, mirroring newInterfaceName.
func (c *Compiler) newEnumName() string {
	c.enumIndex++
	return fmt.Sprintf("enums#%d", c.enumIndex)
}

// Bytecode returns compiled Bytecode ready to run in VM.
func (c *Compiler) Bytecode() *Bytecode {
	var lastOp Opcode
	var operands = make([]int, 0, 4)
	var jumpPos = make(map[int]struct{})
	var offset int
	var i int

	for i < len(c.instructions) {
		lastOp = Opcode(c.instructions[i])
		numOperands := OpcodeOperands[lastOp]
		operands, offset = ReadOperands(
			numOperands,
			c.instructions[i+1:],
			operands,
		)

		switch lastOp {
		case OpJump, OpJumpFalsy, OpAndJump, OpOrJump, OpJumpNotNil, OpJumpNotNo:
			jumpPos[operands[0]] = struct{}{}
		}

		delete(jumpPos, i)
		i += offset + 1
	}

	if lastOp != OpReturn || len(jumpPos) > 0 {
		if c.checkReturn {
			// the end of the body reached: nil, of the declared type too
			c.emit(nil, OpNil)
			c.emit(nil, OpCheckReturn)
			c.emit(nil, OpReturn, 1)
		} else {
			c.emit(nil, OpReturn, 0)
		}
	}

	cf := &CompiledFunction{
		Params:       c.symbolTable.params,
		NamedParams:  c.symbolTable.namedParams,
		NumLocals:    c.symbolTable.maxDefinition,
		Instructions: c.instructions,
		SourceMap:    c.sourceMap,
		module:       c.module,
		LocalNames:   c.localNames(),
	}

	bc := &Bytecode{
		FileSet:    c.file.Set(),
		Constants:  c.constants,
		Main:       cf,
		NumModules: c.moduleStore.count,
		Modules:    make([]*ModuleSpec, c.moduleStore.count),
		Pool:       c.constsPool,
	}
	// its functions of its pool — those of a program before it in a
	// Session are of it already; one a compile of its own made (the
	// optimizer's) taken into its constants is now of it
	if c.constsPool != 0 {
		cf.pool = c.constsPool
		for _, k := range c.constants {
			if f, ok := k.(*CompiledFunction); ok {
				f.pool = c.constsPool
			}
		}
	}

	for i, item := range c.moduleStore.items {
		bc.Modules[i] = item.ModuleSpec
		// a module's init compiled by a compile of its own: of the program's
		// pool too
		if c.constsPool != 0 && item.ModuleSpec != nil && item.ModuleSpec.InitCompiledFunc != nil {
			item.ModuleSpec.InitCompiledFunc.pool = c.constsPool
		}
	}

	return bc
}

// CompileStmts compiles parser.Stmt and builds Bytecode.
func (c *Compiler) compileStmts(stmt ...node.Stmt) (err error) {
	stmt, err = c.expandGenerics(stmt)
	if err != nil {
		return err
	}
	if err = c.expandNew(stmt); err != nil {
		return err
	}
	return c.hoisted(stmt, func() error { return c.compileStmtList(stmt...) })
}

// compileStmtList compiles the statements of a list whose consts are
// c.hoist.
func (c *Compiler) compileStmtList(stmt ...node.Stmt) (err error) {
	l := len(stmt)
	// the scopes the examples of the list opened (compileExample) close with it
	examples := c.exampleScopes
	defer func() {
		for ; c.exampleScopes > examples; c.exampleScopes-- {
			c.symbolTable = c.symbolTable.Parent(false)
		}
	}()

	if l == 0 {
		return nil
	}

stmts:
	for i := 0; i < l; i++ {
		switch stmt[i].(type) {
		case *node.MixedTextStmt, *node.MixedValueStmt:
			var j = i + 1
		l2:
			for j < l {
				switch stmt[j].(type) {
				case *node.MixedTextStmt, *node.MixedValueStmt:
					j++
				default:
					break l2
				}
			}

			for _, s := range stmt[i:j] {
				if _, err = c.hoistStmt(s); err != nil {
					return
				}
			}

			var exprs = make([]node.Expr, j-i)

			for z, s := range stmt[i:j] {
				switch t := s.(type) {
				case *node.MixedTextStmt:
					lit := t.ValidLit()
					exprs[z] = &node.RawStrLit{
						Literal:    lit.Value,
						LiteralPos: lit.Pos,
					}
				case *node.MixedValueStmt:
					exprs[z] = t.Expr
				}
			}

			var (
				wf = c.opts.MixedWriteFunction
				na node.CallExprNamedArgs
			)
			if wf == nil {
				wf = &node.IdentExpr{
					Name:    "write",
					NamePos: exprs[0].Pos(),
				}
			}
			if c.opts.MixedExprToTextFunc != nil {
				na = *new(node.CallExprNamedArgs).AppendS("convert", c.opts.MixedExprToTextFunc)
			}
			// Push the synthetic write() call onto the compile stack (via atDo) so
			// nested nodes see it as their parent. Without it, compiling a selector
			// argument (`{%= x.y %}`) leaves pushSelector reading c.stack[-1].
			callExpr := &node.CallExpr{
				Func: wf,
				CallArgs: node.CallArgs{
					Args:      node.CallExprPositionalArgs{Values: exprs},
					NamedArgs: na,
				},
			}
			err = c.atDo(callExpr, func() error { return c.compileCallExpr(callExpr) })
			if err != nil {
				return
			}
			i = j - 1
			continue stmts
		default:
			// `= EXPR` after it (issue #22): the value of the statement checked
			var vc *node.ValueCheckStmt
			if i+1 < l {
				vc, _ = stmt[i+1].(*node.ValueCheckStmt)
			}
			// `{ … }` or `example { … }` then `<<<`: the output of the whole block
			if c.opts.Checks && i+1 < l {
				if oc, ok := stmt[i+1].(*node.OutputCheckStmt); ok && oc.Target == nil {
					switch stmt[i].(type) {
					case *node.BlockStmt, *node.ExampleStmt:
						if err = c.compileBlockOutputCheck(stmt[i], oc); err != nil {
							return
						}
						i++
						continue
					}
				}
			}
			if vc != nil && c.opts.Checks {
				if es, ok := stmt[i].(*node.ExprStmt); ok {
					// its value, not dropped: the check takes it
					if err = c.compileValueCheck(vc, func() error { return c.Compile(es.Expr) }); err != nil {
						return
					}
					i++
					continue
				}
			}
			var done bool
			if done, err = c.hoistStmt(stmt[i]); err != nil {
				return
			}
			if !done {
				if err = c.Compile(stmt[i]); err != nil {
					return
				}
			}
			if vc != nil {
				if c.opts.Checks {
					got := checkedValue(stmt[i])
					if got == nil {
						return c.Errorf(vc, "`=` after a statement with no value")
					}
					if err = c.compileValueCheck(vc, func() error { return c.Compile(got) }); err != nil {
						return
					}
				}
				i++
			}
		}
	}

	return nil
}

// Compile compiles parser.Node and builds Bytecode.
func (c *Compiler) Compile(nd ast.Node) error {
	defer c.at(nd)()
	if c.trace != nil {
		if nd != nil {
			defer untracec(tracec(c, fmt.Sprintf("%s (%s)",
				nd.String(), reflect.TypeOf(nd).Elem().Name())))
		} else {
			defer untracec(tracec(c, ReprQuote("nil")))
		}
	}

	switch nt := nd.(type) {
	case *ModuleStmt:
		if err := c.CompileModule(nt); err != nil {
			return err
		}
	case *namedParamValue:
		if err := c.compileNamedParamValue(nt); err != nil {
			return err
		}
	case *parser.File:
		if err := c.compileFile(nt); err != nil {
			return err
		}
	case *node.ExampleStmt:
		return c.compileExample(nt)
	case *node.ValueCheckStmt:
		// one not after a statement (compileStmtList takes those)
		if c.opts.Checks {
			return c.Errorf(nt, "`=` after a statement with no value")
		}
	case *node.OutputCheckStmt:
		return c.compileOutputCheck(nt)
	case *node.ExprStmt:
		// A bare `match … { … }` statement is compiled in statement context
		// (asExpr=false): a block arm's `return` is a normal function return, and
		// the match's value is discarded. Every match now yields one value, so it
		// is always popped.
		if m, ok := nt.Expr.(*node.MatchExpr); ok {
			if err := c.compileMatchExprAs(m, false); err != nil {
				return err
			}
			c.emit(nt, OpPop)
			break
		}
		if err := c.Compile(nt.Expr); err != nil {
			return err
		}
		c.emit(nt, OpPop)
	case *node.FuncStmt:
		if err := c.compileFuncStmt(nt); err != nil {
			return err
		}
	case *node.IncDecStmt:
		op := token.AddAssign
		if nt.Token == token.Dec {
			op = token.SubAssign
		}
		return c.compileAssignStmt(
			nt,
			[]node.Expr{nt.Expr},
			[]node.Expr{&node.IntLit{Value: 1, ValuePos: nt.TokenPos}},
			token.Var,
			op,
		)
	case *node.ParenExpr:
		return c.Compile(nt.Expr)
	case *node.MultiParenExpr:
		return c.compileMultiParenExpr(nt)
	case *node.BroadcastExpr:
		return c.compileBroadcastExpr(nt)
	case *node.BinaryExpr:
		switch nt.Token {
		case token.LAnd, token.LOr, token.Nullich, token.NoCoalesce:
			return c.compileLogical(nt)
		case token.Absent:
			return c.compileAbsent(nt)
		default:
			return c.compileBinaryExpr(nt)
		}
	case *node.OrExpr:
		return c.compileOrExpr(nt)
	case *node.MatchExpr:
		// value-used position (assignment RHS, argument, return value, …): a block
		// arm's `return` yields the match's value.
		return c.compileMatchExprAs(nt, true)
	case *node.WithExpr:
		return c.compileWithExpr(nt)
	case *node.RegexLit:
		return c.compileRegexLit(nt)
	case *node.ArrayComprehension:
		return c.compileArrayComprehension(nt)
	case *node.DictComprehension:
		return c.compileDictComprehension(nt)
	case *node.IndexEndExpr:
		return c.compileIndexEnd(nt)
	case *node.IntLit:
		c.emit(nt, OpConstant, c.addConstant(Int(nt.Value)))
	case *node.UintLit:
		c.emit(nt, OpConstant, c.addConstant(Uint(nt.Value)))
	case *node.FloatLit:
		c.emit(nt, OpConstant, c.addConstant(Float(nt.Value)))
	case *node.DecimalLit:
		c.emit(nt, OpConstant, c.addConstant(Decimal(nt.Value)))
	case *node.BoolLit:
		if nt.Value {
			c.emit(nt, OpTrue)
		} else {
			c.emit(nt, OpFalse)
		}
	case *node.FlagLit:
		if nt.Value {
			c.emit(nt, OpYes)
		} else {
			c.emit(nt, OpNo)
		}
	case *node.StrLit:
		c.emit(nt, OpConstant, c.addConstant(Str(nt.Value())))
	case *node.RawStrLit:
		c.emit(nt, OpConstant, c.addConstant(RawStr(nt.Value())))
	case *node.RawHeredocLit:
		c.emit(nt, OpConstant, c.addConstant(RawStr(nt.Value())))
	case *node.HeredocLit:
		c.emit(nt, OpConstant, c.addConstant(Str(nt.Value())))
	case *node.CodeStrLit:
		c.emit(nt, OpConstant, c.addConstant(Str(nt.Value())))
	case *node.BytesLit:
		b, err := nt.Bytes()
		if err != nil {
			return c.Errorf(nt, "invalid bytes literal: %v", err)
		}
		c.emit(nt, OpConstant, c.addConstant(Bytes(b)))
	case *node.DurationLit:
		d, err := strToDuration(nt.StrValue())
		if err != nil {
			return c.Errorf(nt, "invalid duration literal: %v", err)
		}
		c.emit(nt, OpConstant, c.addConstant(d))
	case *node.DateTimeLit:
		obj, err := dateTimeLitObject(nt.Kind, nt.Body)
		if err != nil {
			return c.Errorf(nt, "invalid %s literal: %v", nt.Kind.Suffix(), err)
		}
		c.emit(nt, OpConstant, c.addConstant(obj))
	case *node.CharLit:
		c.emit(nt, OpConstant, c.addConstant(Char(nt.Value)))
	case *node.SymbolLit:
		c.emit(nt, OpConstant, c.addConstant(Str(nt.Value())))
	case *node.NilLit:
		c.emit(nt, OpNil)
	case *node.StdInLit:
		c.emit(nt, OpStdIn)
	case *node.StdOutLit:
		c.emit(nt, OpStdOut)
	case *node.StdErrLit:
		c.emit(nt, OpStdErr)
	case *node.DotFileNameLit:
		c.emit(nt, OpDotName)
	case *node.DotFileLit:
		c.emit(nt, OpDotFile)
	case *node.IsMainLit:
		c.emit(nt, OpIsMain)
	case *node.ModuleLit:
		c.emit(nt, OpModule)
	case *node.ModLit:
		c.emit(nt, OpModule)
	case *node.FilesLit:
		c.emit(nt, OpFiles)
	case *node.IncludeStmt:
		return c.compileIncludeStmt(nt)
	case *node.GlobalsLit:
		c.emit(nt, OpGlobals)
	case *node.EnvLit:
		c.emit(nt, OpEnv)
	case *node.DeleteStmt:
		return c.compileDeleteStmt(nt)
	case *node.CalleeKeywordExpr:
		c.emit(nt, OpCallee)
	case *node.ArgsKeywordExpr:
		c.emit(nt, OpArgs)
	case *node.NamedArgsKeywordExpr:
		c.emit(nt, OpNamedArgs)
	case *node.UnaryExpr:
		return c.compileUnaryExpr(nt)
	case *node.ThrowExpr:
		return c.compileThrowExpr(nt)
	case *node.IfStmt:
		return c.compileIfStmt(nt)
	case *node.TryStmt:
		return c.compileTryStmt(nt)
	case *node.CatchStmt:
		return c.compileCatchStmt(nt)
	case *node.FinallyStmt:
		return c.compileFinallyStmt(nt)
	case *node.ThrowStmt:
		return c.compileThrowStmt(nt)
	case *node.DeferStmt:
		return c.compileDeferStmt(nt)
	case *node.WithStmt:
		return c.compileWithStmt(nt)
	case *node.ForStmt:
		return c.compileForStmt(nt)
	case *node.ForInStmt:
		return c.compileForInStmt(nt)
	case *node.BranchStmt:
		return c.compileBranchStmt(nt)
	case *node.BlockStmt:
		return c.compileBlockStmt(nt)
	case *node.DeclStmt:
		return c.compileDeclStmt(nt)
	case *node.AssignStmt:
		if nt.Token == token.AbsentAssign {
			return c.compileAbsentAssign(nt)
		}
		return c.compileAssignStmt(nt, nt.LHS, nt.RHS, token.Var, nt.Token)
	case *node.IdentExpr:
		return c.compileIdent(nt)
	case *node.ArrayExpr:
		return c.compileArrayLit(nt)
	case *node.DictExpr:
		return c.compileDictLit(nt)
	case *node.FuncDefLit:
		return c.Compile(nt.Expr)
	case *node.KeyValueArrayLit:
		return c.compileKeyValueArrayLit(nt)
	case *node.SelectorExpr: // selector on RHS side
		return c.compileSelectorExpr(nt)
	case *node.NullishSelectorExpr: // selector on RHS side
		return c.compileNullishSelectorExpr(nt)
	case *node.IndexExpr:
		return c.compileIndexExpr(nt)
	case *node.SliceExpr:
		return c.compileSliceExpr(nt)
	case *node.FuncExpr:
		return c.compileFuncExpr(nt)
	case *node.MethodExpr:
		return c.compileMethodExpr(nt)
	case *node.FuncWithMethodsStmt:
		return c.compileFuncWithMethodsStmt(nt)
	case *node.FuncWithMethodsExpr:
		return c.compileFuncWithMethodsExpr(nt)
	case *node.PropStmt:
		return c.compilePropStmt(nt)
	case *node.PropExpr:
		return c.compilePropExpr(nt)
	case *node.TypeDeclStmt:
		return c.compileClassStmt(nt)
	case *node.TypeLitExpr:
		return c.compileClassExpr(nt)
	case *node.EnumStmt:
		return c.compileEnumStmt(nt)
	case *node.EnumExpr:
		return c.compileEnumExpr(nt)
	case *node.FuncHeaderExpr:
		return c.compileFuncHeaderExpr(nt)
	case *node.ArrayTypeExpr:
		return c.compileArrayTypeExpr(nt)
	case *node.PtrTypeExpr:
		return c.compileStructuralTypeExpr(nt)
	case *node.TypedArrayTypeStmt:
		return c.compileTypedArrayTypeStmt(nt)
	case *node.TypedDictTypeStmt:
		return c.compileTypedDictTypeStmt(nt)
	case *node.TypedDictTypeExpr:
		return c.Compile(typedDictTypeCall(nt))
	case *node.TypeArgsExpr:
		// `X[A, B]` of a type that is not a generic of gad (those are
		// expanded): X indexed by the array of its type arguments —
		// `DictType[str, int]`
		return c.Compile(typeArgsIndex(nt))
	case *node.ContractStmt:
		return c.compileContractStmt(nt)
	case *node.ContractExpr:
		return c.compileContractExpr(nt)
	case *node.TypeUnionExpr:
		return c.compileTypeUnionExpr(nt)
	case *node.MethodInterfaceStmt:
		return c.compileMethodInterfaceStmt(nt)
	case *node.MethodInterfaceExpr:
		return c.compileMethodInterfaceExpr(nt)
	case *node.InterfaceStmt:
		return c.compileInterfaceStmt(nt)
	case *node.TestStmt:
		return c.compileTestStmt(nt)
	case *node.InterfaceExpr:
		return c.compileInterfaceExpr(nt)
	case *node.ClosureExpr:
		return c.compileClosureLit(nt)
	case *node.KeyValueLit:
		return c.compileKeyValueLit(nt)
	case *node.ReturnStmt:
		return c.compileReturn(&nt.Return)
	case *node.ReturnExpr:
		return c.compileReturn(&nt.Return)
	case *node.CallExpr:
		return c.compileCallExpr(nt)
	case *node.NullishCallExpr:
		return c.compileNullishCallExpr(nt)
	case *node.ImportExpr:
		return c.compileImportExpr(nt)
	case *node.EmbedExpr:
		return c.compileEmbedExpr(nt)
	case *node.CondExpr:
		return c.compileCondExpr(nt)
	case *node.MixedTextStmt:
		return c.compileStmts(nt)
	case *node.EmptyStmt, *node.ConfigStmt:
	case *node.CodeBeginStmt, *node.CodeEndStmt:
		return nil
	case *node.MixedTextExpr:
		c.emit(nt, OpConstant, c.addConstant(RawStr(nt.Stmt.Value())))
	case *node.InterpolatedStringLit:
		return c.compileInterpolatedStringLit(nt)
	case *node.TypedIdentExpr:
		return c.compileTypedIdentExpr(nt)
	case *node.NamedArgVarLit:
		return c.compileNamedArgVarLit(nt)
	case *node.Ptr:
		return c.compilePtr(nt)
	case *node.ComputedExpr:
		return c.compileComputedExpr(nt)
	case *node.ExportStmt:
		return c.compileExportStmt(nt)
	case *node.ToRaw:
		return c.compileToRawExpr(nt)
	case nil:
	default:
		if c.opts.FallbackFunc != nil {
			return c.opts.FallbackFunc(c, nd)
		}
		return c.Errorf(nt, `%[1]T "%[1]v" not implemented`, nt)
	}
	return nil
}

func (c *Compiler) at(nd ast.Node) func() {
	c.stack = append(c.stack, nd)
	return func() {
		c.stack = c.stack[:len(c.stack)-1]
	}
}

func (c *Compiler) atDo(nd ast.Node, do func() error) error {
	defer c.at(nd)()
	return do()
}

func (c *Compiler) changeOperand(opPos int, operand ...int) {
	op := c.instructions[opPos]
	inst := make([]byte, 0, 8)
	inst, err := MakeInstruction(inst, Opcode(op), operand...)
	if err != nil {
		panic(err)
	}
	c.replaceInstruction(opPos, inst)
}

func (c *Compiler) replaceInstruction(pos int, inst []byte) {
	copy(c.instructions[pos:], inst)
	if c.trace != nil {
		printTrace(len(c.stack), c.trace, fmt.Sprintf("REPLC %s",
			FormatInstructions(nil, c.constants, c.instructions[pos:], pos)[0]))
	}
}

func (c *Compiler) addConstant(obj Object) (index int) {
	defer func() {
		if c.trace != nil {
			printTrace(len(c.stack), c.trace,
				fmt.Sprintf("CONST %04d %v", index, obj))
		}
	}()

	switch obj.(type) {
	case Int, Uint, Str, RawStr, Bool, Flag, Float, Char, *NilType, Decimal, UUID:
		i, ok := c.constsCache[obj]
		if ok {
			index = i
			return
		}
	case *CompiledFunction:
		return c.addCompiledFunction(obj)
	default:
		// unhashable types cannot be stored in constsCache, append them to constants slice
		// and return index
		index = len(c.constants)
		c.constants = append(c.constants, obj)
		return
	}

	index = len(c.constants)
	c.constants = append(c.constants, obj)
	c.constsCache[obj] = index
	return
}

func (c *Compiler) addCompiledFunction(obj Object) (index int) {
	// Currently, caching compiled functions is only effective for functions
	// used in const declarations.
	// e.g.
	// const (
	// 	f = func() { return 1 }
	// 	g
	// )
	//
	cf := obj.(*CompiledFunction)
	key := cf.hash32()
	arr, ok := c.cfuncCache[key]
	if ok {
		for _, idx := range arr {
			var f *CompiledFunction
			switch t := c.constants[idx].(type) {
			case *CompiledFunction:
				f = t
			case *Func:
				f = t.defaul.(*CompiledFunction)
			}
			if f.identical(cf) && f.equalSourceMap(cf) {
				return idx
			}
		}
	}
	index = len(c.constants)
	c.constants = append(c.constants, cf)
	c.cfuncCache[key] = append(c.cfuncCache[key], index)
	return
}

func (c *Compiler) emit(nd ast.Node, opcode Opcode, operands ...int) int {
	filePos := source.NoPos
	if nd != nil {
		filePos = nd.Pos()
	}
	return c.emitPos(filePos, nd, opcode, operands...)
}

func (c *Compiler) emitPos(filePos source.Pos, nd ast.Node, opcode Opcode, operands ...int) int {
	inst := make([]byte, 0, 8)
	inst, err := MakeInstruction(inst, opcode, operands...)
	if err != nil {
		panic(err)
	}

	pos := c.addInstruction(inst)
	c.sourceMap[pos] = int(filePos)

	if c.trace != nil {
		printTrace(len(c.stack), c.trace, fmt.Sprintf("EMIT %s",
			FormatInstructions(nil, c.constants, c.instructions[pos:], pos)[0]))
	}
	return pos
}

func (c *Compiler) addInstruction(b []byte) int {
	posNewIns := len(c.instructions)
	c.instructions = append(c.instructions, b...)
	return posNewIns
}

func (c *Compiler) checkCyclicImports(nd ast.Node, moduleName string) error {
	p := c

	for p != nil {
		if p.module.Name == moduleName {
			names := []string{strconv.Quote(moduleName)}
			p2 := c
			for p2 != nil {
				names = append(names, strconv.Quote(p2.module.Name))
				p2 = p2.parent
			}
			slices.Reverse(names)
			return c.Errorf(nd, "cyclic module import: %s", strings.Join(names, " → "))
		}
		p = p.parent
	}

	return nil
}

func (c *Compiler) addModule(typ int, spec *ModuleSpec) *storeItem {
	storeIndex := c.moduleStore.count
	spec.Index = storeIndex
	c.moduleStore.count++
	item := &storeItem{
		typ:        typ,
		storeIndex: storeIndex,
		ModuleSpec: spec,
	}
	c.moduleStore.store[spec.Name] = item
	c.moduleStore.items = append(c.moduleStore.items, item)
	return item
}

func (c *Compiler) addEmbed(embedded *Embedded) int {
	index := c.addConstant(embedded)
	c.embeddedStore[embedded.Name] = index
	return index
}

func (c *Compiler) getModule(name string) (*storeItem, bool) {
	index, ok := c.moduleStore.store[name]
	return index, ok
}

func (c *Compiler) getEmbed(name string) (constantIndex int, e *Embedded, ok bool) {
	if constantIndex, ok = c.embeddedStore[name]; ok {
		e = c.constants[constantIndex].(*Embedded)
	}
	return
}

func (c *Compiler) top() (r *Compiler) {
	r = c
	for r.parent != nil {
		r = r.parent
	}
	return
}

func (c *Compiler) BaseModuleMap() *ModuleMap {
	return c.top().moduleMap
}

func (c *Compiler) BaseEmbedMap() *EmbeddedMap {
	return c.top().embeddedMap
}

func (c *Compiler) compileSourceModule(
	nd ast.Node,
	module *ModuleSpec,
	moduleMap *ModuleMap,
	src []byte,
	kind SourceKind,
) (bc *Bytecode, err error) {
	modFile := c.file.Set().AddFileData(module.URL, -1, src)
	var trace io.Writer
	if c.opts.TraceParser {
		trace = c.trace
	}

	// The dialect of the imported source drives how it is parsed; the Gadx
	// fallback is always installed, so lowered Gadx nodes compile regardless.
	var file *parser.File
	if file, err = parseSourceFile(modFile, kind, trace); err != nil {
		return
	}

	symbolTable := NewSymbolTable(c.symbolTable.builtins).
		DisableBuiltin(c.symbolTable.DisabledBuiltins()...)

	fork := c.fork(modFile, moduleMap, symbolTable)

	err = fork.optimize(file)
	if err != nil && err != errSkip {
		err = c.error(nd, err)
		return
	}

	if err = fork.Compile(&ModuleStmt{
		Module: module,
		File:   file,
	}); err != nil {
		return
	}

	bc = fork.Bytecode()
	bc.Main.FuncName = "#main"
	return
}

func (c *Compiler) compileModule(
	nd ast.Node,
	importable Importable,
	module *ModuleSpec,
	moduleMap *ModuleMap,
	src []byte,
	kind SourceKind,
) (err error) {
	var bc *Bytecode
	if cimp, ok := importable.(CompilableImporter); ok {
		if bc, err = cimp.CompileModule(c, nd, module, moduleMap, src); err != nil {
			return
		}
	} else if bc, err = c.compileSourceModule(nd, module, moduleMap, src, kind); err != nil {
		return
	}

	if bc.Main.NumLocals > 256 {
		return c.error(nd, ErrSymbolLimit)
	}
	c.constants = bc.Constants
	module.InitCompiledFunc = bc.Main
	return
}

func (c *Compiler) enterLoop() *loopStmts {
	loop := &loopStmts{lastTryCatchIndex: c.tryCatchIndex}
	c.loops = append(c.loops, loop)
	c.loopIndex++

	if c.trace != nil {
		printTrace(len(c.stack), c.trace, "LOOPE", c.loopIndex)
	}
	return loop
}

func (c *Compiler) leaveLoop() {
	if c.trace != nil {
		printTrace(len(c.stack), c.trace, "LOOPL", c.loopIndex)
	}
	c.loops = c.loops[:len(c.loops)-1]
	c.loopIndex--
}

// enterMatchExpr pushes a match-return context (see matchExprCtx). Call only for
// an expression-context match, so `return` in a block arm yields the match value.
func (c *Compiler) enterMatchExpr() *matchExprCtx {
	m := &matchExprCtx{lastTryCatchIndex: c.tryCatchIndex}
	c.matchExprs = append(c.matchExprs, m)
	return m
}

func (c *Compiler) leaveMatchExpr() {
	c.matchExprs = c.matchExprs[:len(c.matchExprs)-1]
}

// currentMatchExpr returns the innermost active expression-context match, or nil.
func (c *Compiler) currentMatchExpr() *matchExprCtx {
	if n := len(c.matchExprs); n > 0 {
		return c.matchExprs[n-1]
	}
	return nil
}

func (c *Compiler) currentLoop() *loopStmts {
	if c.loopIndex >= 0 {
		return c.loops[c.loopIndex]
	}
	return nil
}

func (c *Compiler) fork(
	file *source.File,
	moduleMap *ModuleMap,
	st *SymbolTable,
) *Compiler {
	child := NewCompiler(st, nil, file, CompileOptions{
		ParserOptions:  c.opts.ParserOptions,
		ScannerOptions: c.opts.ScannerOptions,
		CompilerOptions: CompilerOptions{
			Context:           c.opts.Context,
			EmbededdMap:       c.embeddedMap,
			ModuleMap:         moduleMap,
			Constants:         c.constants,
			Trace:             c.trace,
			TraceParser:       c.opts.TraceParser,
			TraceCompiler:     c.opts.TraceCompiler,
			TraceOptimizer:    c.opts.TraceOptimizer,
			OptimizerMaxCycle: c.opts.OptimizerMaxCycle,
			OptimizeConst:     c.opts.OptimizeConst,
			OptimizeExpr:      c.opts.OptimizeExpr,
			moduleStore:       c.moduleStore,
			constsCache:       c.constsCache,
			FallbackFunc:      c.opts.FallbackFunc,
			Checks:            c.opts.Checks,
		},
	})

	child.module = c.module
	child.parent = c
	child.cfuncCache = c.cfuncCache
	child.stack = c.stack
	// `end` in a function in the brackets: of what they index, a free variable
	child.indexOwners = c.indexOwners[:len(c.indexOwners):len(c.indexOwners)]
	// the type parameters of an enclosing function: free variables here
	child.typeParamCells = c.typeParamCells
	return child
}

func (c *Compiler) error(nd ast.Node, err error) error {
	return &CompilerError{
		FileSet: c.file.Set(),
		Node:    nd,
		Err:     err,
	}
}

func (c *Compiler) Errorf(
	nd ast.Node,
	format string,
	args ...any,
) error {
	return &CompilerError{
		FileSet: c.file.Set(),
		Node:    nd,
		Err:     fmt.Errorf(format, args...),
	}
}

// warnf records a non-fatal compiler warning anchored at nd. It funnels into the
// root compiler so warnings from imported modules (compiled in forks) reach the
// top-level CompileResult.Warnings.
func (c *Compiler) warnf(nd ast.Node, format string, args ...any) {
	root := c.top()
	root.warnings = append(root.warnings, &CompilerWarning{
		FileSet: c.file.Set(),
		Node:    nd,
		Err:     fmt.Errorf(format, args...),
	})
}

// Warnings returns the non-fatal diagnostics collected during compilation
// (funneled from every module fork into the root compiler).
func (c *Compiler) Warnings() []*CompilerWarning {
	return c.top().warnings
}

func printTrace(indent int, trace io.Writer, a ...any) {
	const (
		dots = ". . . . . . . . . . . . . . . . . . . . . . . . . . . . . . . "
		n    = len(dots)
	)

	i := 2 * indent
	for i > n {
		_, _ = fmt.Fprint(trace, dots)
		i -= n
	}

	_, _ = fmt.Fprint(trace, dots[0:i])
	_, _ = fmt.Fprintln(trace, a...)
}

func tracec(c *Compiler, msg string) *Compiler {
	printTrace(len(c.stack), c.trace, msg, "{")
	return c
}

func untracec(c *Compiler) {
	x := len(c.stack)
	printTrace(x, c.trace, "}")
}

// MakeInstruction returns a bytecode for an Opcode and the operands.
//
// Provide "buf" slice which is a returning value to reduce allocation or nil
// to create new byte slice. This is implemented to reduce compilation
// allocation that resulted in -15% allocation, +2% speed in compiler.
// It takes ~8ns/op with zero allocation.
//
// Returning error is required to identify bugs faster when VM and Opcodes are
// under heavy development.
//
// Warning: Unknown Opcode causes panic!
func MakeInstruction(buf []byte, op Opcode, args ...int) ([]byte, error) {
	operands := OpcodeOperands[op]
	if len(operands) != len(args) {
		return buf, fmt.Errorf(
			"MakeInstruction: %s expected %d operands, but got %d",
			OpcodeNames[op], len(operands), len(args),
		)
	}

	buf = append(buf[:0], byte(op))
	switch op {
	case OpGetBuiltin, OpConstant, OpDict, OpArray, OpGetGlobal, OpSetGlobal, OpJump,
		OpJumpFalsy, OpAndJump, OpOrJump, OpKeyValueArray, OpJumpNil, OpJumpNotNil, OpJumpNotNo,
		OpLoadModule, OpEnvSet, OpInterfaceBind, OpPushSource, OpInterfaceExtends, OpInterfaceDefaults:
		buf = append(buf, byte(args[0]>>8))
		buf = append(buf, byte(args[0]))
		return buf, nil
	case OpSetupTry, OpIterNextElse:
		buf = append(buf, byte(args[0]>>8))
		buf = append(buf, byte(args[0]))
		buf = append(buf, byte(args[1]>>8))
		buf = append(buf, byte(args[1]))
		return buf, nil
	case OpClosure:
		buf = append(buf, byte(args[0]>>8))
		buf = append(buf, byte(args[0]))
		buf = append(buf, byte(args[1]))
		return buf, nil
	case OpCall, OpCallName, OpInitModule, OpAddMethod, OpAddMethodOverride, OpSelfAssignN, OpBroadcast:
		buf = append(buf, byte(args[0]))
		buf = append(buf, byte(args[1]))
		return buf, nil
	case OpReturn, OpSetReturn, OpBinary, OpUnary, OpSelfAssign, OpGetIndex, OpGetLocal,
		OpSetLocal, OpGetFree, OpSetFree, OpGetLocalPtr, OpGetFreePtr, OpThrow,
		OpFinalizer, OpDefineLocal, OpKeyValue, OpMakeTypeUnion, OpMakeTypeUnionMeta:
		buf = append(buf, byte(args[0]))
		return buf, nil
	case OpEqual, OpNotEqual, OpNil, OpTrue, OpFalse, OpYes, OpNo, OpPop, OpSliceIndex,
		OpSetIndex, OpIterInit, OpIterNext, OpIterKey, OpIterValue,
		OpSetupCatch, OpSetupFinally, OpNoOp, OpCallee, OpArgs, OpNamedArgs,
		OpStdIn, OpStdOut, OpStdErr, OpIsNil, OpNotIsNil, OpDotName, OpDotFile, OpIsMain, OpNotIsMain, OpModule, OpGlobals,
		OpNamedParamsVar, OpNamedParamValue, OpComputedValue, OpExtendModule, OpExtendModuleConst, OpSetReturnModule, OpToRawStr,
		OpAssign, OpAssignTransform, OpAssignTransformStrict, OpEnv, OpEnvGet, OpDelete,
		OpPopSource, OpFiles, OpVarPtr, OpAddrOfIndex, OpCheckReturn:
		return buf, nil
	default:
		return buf, &Error{
			Name:    "MakeInstruction",
			Message: fmt.Sprintf("unknown Opcode %d %s", op, OpcodeNames[op]),
		}
	}
}

// FormatInstructions returns string representation of bytecode instructions.
func FormatInstructions(builtins *Builtins, constants Array, b []byte, posOffset int) []string {
	var out []string
	var operands = make([]int, 0, 4)
	var offset int
	var i int

	for i < len(b) {
		op := Opcode(b[i])
		numOperands := OpcodeOperands[op]
		operands, offset = ReadOperands(numOperands, b[i+1:], operands)

		switch len(numOperands) {
		case 0:
			out = append(out, fmt.Sprintf("%04d %-7s", posOffset+i, OpcodeNames[op]))
		case 1:
			f, args := "%04d %-7s %-5d", []any{posOffset + i, OpcodeNames[op], operands[0]}

			switch op {
			case OpGetBuiltin:
				f += " " + repr.Quote("%s")
				var arg any
				t := BuiltinType(operands[0])
				if t > BuiltinEnd_ && builtins != nil {
					o := builtins.Objects[t]
					arg = ReprQuoteTyped(o.Type().FullName(), o.ToString())
				} else {
					arg = t
				}
				args = append(args, arg)
			case OpConstant:
				if constants != nil {
					i := operands[0]
					if i < len(constants) {
						cons := constants[operands[0]]
						f += " " + repr.QuoteTyped("%s", "%s")
						args = append(args, cons.Type().String(), cons.ToString())
					} else {
						f += " " + repr.QuoteTyped("bad const", "%d")
						args = append(args, i)
					}
				}
			case OpBinary, OpUnary, OpSelfAssign:
				f += " " + repr.Quote("%s")
				args = append(args, token.Token(operands[0]).String())
			}
			out = append(out, fmt.Sprintf(f, args...))
		case 2:
			f := "%04d %-7s %-5d %-5d"
			args := []any{posOffset + i, OpcodeNames[op],
				operands[0], operands[1]}
			out = append(out, fmt.Sprintf(f, args...))
		}
		i += 1 + offset
	}
	return out
}

// IterateInstructions iterate instructions and call given function for each instruction.
// Note: Do not use operands slice in callback, it is reused for less allocation.
func IterateInstructions(insts []byte,
	fn func(pos int, opcode Opcode, operands []int, offset int) bool) {
	operands := make([]int, 0, 4)
	var offset int

	for i := 0; i < len(insts); i++ {
		numOperands := OpcodeOperands[insts[i]]
		operands, offset = ReadOperands(numOperands, insts[i+1:], operands)
		if !fn(i, Opcode(insts[i]), operands, offset) {
			break
		}
		i += offset
	}
}

func newModuleStore() *moduleStore {
	return &moduleStore{
		store: make(map[string]*storeItem),
	}
}

func (ms *moduleStore) reset() *moduleStore {
	ms.count = 0
	ms.items = nil
	for k := range ms.store {
		delete(ms.store, k)
	}
	return ms
}

func newEmbeddedStore() map[string]int {
	return make(map[string]int)
}
