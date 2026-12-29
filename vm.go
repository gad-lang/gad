// Copyright (c) 2020-2023 Ozan Hacıbekiroğlu.
// Use of this source code is governed by a MIT License
// that can be found in the LICENSE file.

package gad

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/gad-lang/gad/parser/source"
	"github.com/gad-lang/gad/token"
)

const (
	stackSize = 2048
	frameSize = 1024
)

// VM executes the instructions in Bytecode.
type VM struct {
	abort int64
	// killed: aborted for good (Kill) — no run of it, nor of a VM forked of
	// its tree, clears it
	killed int64
	// allocOn says the run has a quota of allocation (RunOpts.MaxAlloc, its
	// root's): the points that allocate charge it (Charge)
	allocOn bool
	// the quota of the tree's run, at its root: its limit, what was charged,
	// whether it was exceeded
	allocLimit   int64
	allocUsed    int64
	allocOver    int32
	sp           int
	ip           int
	curInsts     []byte
	constants    []Object
	modules      []*ModuleSpec
	stack        [stackSize]Object
	frames       [frameSize]frame
	curFrame     *frame
	frameIndex   int
	bytecode     *Bytecode
	modulesCache Modules
	// sourceStack is the source-name stack of active `include`s (innermost last).
	// `include` wraps its inlined code in OpPushSource/OpPopSource so
	// `@file` reports the included file and `@files` exposes the whole stack. It
	// is empty outside includes, where `@file` falls back to the module URL.
	sourceStack      []SourceStackEntry
	globals          IndexGetSetter
	iterPool         []*StateIteratorObject // free list of internal for-in iterators
	arrayIterPool    []*arrayIterator       // free list of array for-in iterators
	dictIterPool     []*dictIterator        // free list of dict for-in iterators
	kvArrIterPool    []*kvArrayIterator     // free list of key-value-array iterators
	kvArrsIterPool   []*kvArraysIterator    // free list of key-value-arrays iterators
	argsIterPool     []*argsIterator        // free list of args iterators
	pool             vmPool
	mu               sync.Mutex
	err              error
	noPanic          bool
	running          bool                              // true while the instruction loop is on the Go call stack
	noValidateParams bool                              // set by callCompiledInline to skip param-type validation for a pre-validated (safe-args) call
	runFlags         RunFlags                          // per-run options (RunOpts.Flags), e.g. RunFlagSkipReceiverTypeCheck
	readFile         func(path string) ([]byte, error) // RunOpts.ReadFile
	dbg              DebugStepper                      // non-nil only in debug mode; see vm_debug.go

	StdOut, StdErr *StackWriter
	StdIn          *StackReader
	ObjectToWriter ObjectToWriter
	Builtins       *StaticBuiltins
	env            *Env
	// ifaceSat memoizes interface-satisfaction results keyed by (interface, the
	// value's ObjectType), so repeated checks (e.g. a loop over class instances)
	// don't re-validate. It lives on the root VM and is shared by sub-VMs via
	// pool.root; it is dropped (GC'd) with the root VM unless a host-provided
	// cache is injected (SetInterfaceSatCache), which then outlives the VM. Only
	// cached for values whose ObjectType fully determines their members (class
	// instances, reflected Go values) — never dicts, whose keys vary per value.
	ifaceSat *InterfaceSatCache

	*SetupOpts
}

// ifaceSatKey keys the interface-satisfaction cache: the interface value and the
// checked value's ObjectType.
type ifaceSatKey struct {
	iface *Interface
	typ   ObjectType
}

// InterfaceSatCache memoizes interface-satisfaction results. It can be created
// outside a VM with NewInterfaceSatCache and shared/pre-warmed across VMs via
// (*VM).SetInterfaceSatCache; otherwise a root VM lazily creates its own. It is
// safe for concurrent use.
type InterfaceSatCache struct {
	mu sync.Mutex
	m  map[ifaceSatKey]bool
}

// NewInterfaceSatCache returns an empty interface-satisfaction cache, for hosts
// that want to build one outside a VM and inject it via SetInterfaceSatCache.
func NewInterfaceSatCache() *InterfaceSatCache {
	return &InterfaceSatCache{m: make(map[ifaceSatKey]bool)}
}

// Len returns the number of memoized entries.
func (c *InterfaceSatCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}

func (c *InterfaceSatCache) get(k ifaceSatKey) (bool, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[k]
	return v, ok
}

func (c *InterfaceSatCache) put(k ifaceSatKey, v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = make(map[ifaceSatKey]bool)
	}
	c.m[k] = v
}

// rootVM returns the root VM that owns shared state (the interface cache); a
// sub-VM points at it via pool.root, a root VM at itself.
func (vm *VM) rootVM() *VM {
	if vm.pool.root != nil {
		return vm.pool.root
	}
	return vm
}

// SetInterfaceSatCache installs a host-provided interface-satisfaction cache on
// the root VM (shared by sub-VMs). Pass a cache from NewInterfaceSatCache to
// pre-warm or share it across VMs; it then outlives the VM.
func (vm *VM) SetInterfaceSatCache(c *InterfaceSatCache) {
	vm.rootVM().ifaceSat = c
}

// interfaceSatCache returns the root VM's cache, creating a default one on first
// use when none was injected.
func (vm *VM) interfaceSatCache() *InterfaceSatCache {
	root := vm.rootVM()
	if root.ifaceSat == nil {
		root.ifaceSat = NewInterfaceSatCache()
	}
	return root.ifaceSat
}

// ifaceSatGet reads a memoized interface-satisfaction result from the root VM.
func (vm *VM) ifaceSatGet(k ifaceSatKey) (bool, bool) {
	return vm.interfaceSatCache().get(k)
}

// ifaceSatPut stores a memoized interface-satisfaction result on the root VM.
func (vm *VM) ifaceSatPut(k ifaceSatKey, v bool) {
	vm.interfaceSatCache().put(k, v)
}

// NewVM creates a VM object.
func NewVM(builtins *StaticBuiltins, bc *Bytecode) *VM {
	vm := &VM{
		Builtins: builtins,
		bytecode: bc,
	}

	if bc != nil {
		vm.constants = bc.Constants
		vm.modules = bc.Modules
	}

	vm.pool.root = vm
	return vm
}

func (vm *VM) Fork(cf *CompiledFunction, usePool bool) (child *VM) {
	child = vm.pool.acquire(cf, usePool)
	child.Builtins = vm.Builtins
	child.runFlags = vm.runFlags
	// the files the run reads (RunOpts.ReadFile: its roots), in a function,
	// a component, a goroutine of it too — never the disk instead
	child.readFile = vm.readFile
	return child
}

// SetRecover recovers panic when Run panics and returns panic as an error.
// If error handler is present `try-catch-finally`, VM continues to run from catch/finally.
func (vm *VM) SetRecover(v bool) *VM {
	vm.mu.Lock()
	defer vm.mu.Unlock()
	vm.noPanic = v
	return vm
}

// SetBytecode enables to set a new Bytecode.
func (vm *VM) SetBytecode(bc *Bytecode) *VM {
	vm.mu.Lock()
	defer vm.mu.Unlock()
	vm.bytecode = bc
	vm.constants = bc.Constants
	vm.modules = bc.Modules
	vm.modulesCache = nil
	return vm
}

// Clear clears stack by setting nil to stack indexes and removes modules cache.
func (vm *VM) Clear() *VM {
	vm.mu.Lock()
	defer vm.mu.Unlock()

	for i := range vm.stack {
		vm.stack[i] = nil
	}
	vm.pool.clear()
	vm.modulesCache = nil
	vm.globals = nil
	vm.env = nil
	return vm
}

// GetGlobals returns global variables.
func (vm *VM) GetGlobals() Object {
	return vm.globals
}

// GetLocals returns variables from stack up to the NumLocals of given Bytecode.
// This must be called after Run() before Clear().
func (vm *VM) GetLocals(locals []Object) []Object {
	vm.mu.Lock()
	defer vm.mu.Unlock()

	if locals != nil {
		locals = locals[:0]
	} else {
		locals = make([]Object, 0, vm.bytecode.Main.NumLocals)
	}

	for i := range vm.stack[:vm.bytecode.Main.NumLocals] {
		locals = append(locals, vm.stack[i])
	}

	return locals
}

func (vm *VM) ResolveType(ot ObjectType) ObjectType {
	switch t := ot.(type) {
	case BuiltinObjTypeKey:
		return vm.Builtins.Get(BuiltinType(t)).(ObjectType)
	case *BuiltinObjType:
		// a builtin type of the process (an instance's: typeof(time.now())):
		// the VM's copy of it, by its id — a method added to it never
		// another VM's
		if t.builtinType != 0 && vm != nil && vm.Builtins != nil {
			if own, ok := vm.Builtins.Get(t.builtinType).(*BuiltinObjType); ok {
				return own
			}
		}
		return ot
	case *Type:
		// a type of the process (an instance's): the VM's copy of it
		if vm != nil && vm.Builtins != nil {
			if own := vm.Builtins.typeCopy(t); own != nil {
				return own
			}
		}
		return ot
	default:
		return ot
	}
}

// Abort aborts the VM execution. It is safe to call this method from another
// goroutine.
func (vm *VM) Abort() {
	vm.pool.abort(vm)
	atomic.StoreInt64(&vm.abort, 1)
}

// Kill aborts the VM for good: what runs in it now and every run of it after —
// of the VMs forked of its tree too (a function called from Go, a method of a
// class it made) — is aborted (ErrVMAborted), however it is started. A VM
// running code not trusted is killed at its deadline (a run clears an
// Abort before it, never a Kill). It is safe to call this method from
// another goroutine.
func (vm *VM) Kill() {
	atomic.StoreInt64(&vm.killed, 1)
	if r := vm.pool.root; r != nil && r != vm {
		// the whole tree, from its root: what runs in any VM of it now
		atomic.StoreInt64(&r.killed, 1)
		r.Abort()
	}
	vm.Abort()
}

// Charge takes n bytes of the quota of allocation of the run (RunOpts.MaxAlloc,
// of the whole tree of VMs: its root's), before a builtin or a Go function
// allocates them — or after, when they are allocated already. It reports
// false when the quota is spent: the run is aborted then (ErrAllocLimit, not
// caught by the script's try/catch) and the caller returns ErrAllocLimit. No
// quota: always true. It is safe to call this method from another goroutine.
func (vm *VM) Charge(n int64) bool {
	if !vm.allocOn || n <= 0 {
		return true
	}
	r := vm.pool.root
	if r == nil {
		r = vm
	}
	// saturating: n beyond what is left is refused, never added (no
	// overflow of the sum)
	for {
		cur := atomic.LoadInt64(&r.allocUsed)
		if n > r.allocLimit-cur {
			break
		}
		if atomic.CompareAndSwapInt64(&r.allocUsed, cur, cur+n) {
			return true
		}
	}
	atomic.StoreInt32(&r.allocOver, 1)
	r.Abort()
	vm.Abort()
	return false
}

// Allocated is what the run of the VM's tree charged of its quota of
// allocation so far (RunOpts.MaxAlloc; 0 without one) — after the run, what
// it charged in all. It is safe to call this method from another goroutine.
func (vm *VM) Allocated() int64 {
	r := vm.pool.root
	if r == nil {
		r = vm
	}
	return atomic.LoadInt64(&r.allocUsed)
}

// abortErr is the error of a run aborted: its quota of allocation spent
// (ErrAllocLimit), else ErrVMAborted.
func (vm *VM) abortErr() error {
	r := vm.pool.root
	if r == nil {
		r = vm
	}
	if atomic.LoadInt32(&r.allocOver) == 1 {
		return ErrAllocLimit
	}
	return ErrVMAborted
}

// Killed reports whether the VM, or the root of its tree, was killed (Kill).
func (vm *VM) Killed() bool {
	if atomic.LoadInt64(&vm.killed) == 1 {
		return true
	}
	r := vm.pool.root
	return r != nil && r != vm && atomic.LoadInt64(&r.killed) == 1
}

// Aborted reports whether VM is aborted. It is safe to call this method from
// another goroutine.
func (vm *VM) Aborted() bool {
	return atomic.LoadInt64(&vm.abort) == 1
}

func (vm *VM) resetState(args Args, namedArgs *NamedArgs) {
	vm.err = nil
	// a run clears an abort, never a kill
	if vm.Killed() {
		atomic.StoreInt64(&vm.abort, 1)
	} else {
		atomic.StoreInt64(&vm.abort, 0)
	}
	vm.initCurrentFrame(args, namedArgs)
	vm.frameIndex = 1
}

func (vm *VM) Init() *VM {
	return vm.Setup(SetupOpts{})
}

func (vm *VM) Setup(opts SetupOpts) *VM {
	if vm.SetupOpts != nil {
		return vm
	}

	if vm.StdIn == nil {
		vm.StdIn, vm.StdOut, vm.StdErr = NewStackReader(os.Stdin), NewStackWriter(os.Stdout), NewStackWriter(os.Stderr)
	}

	vm.SetupOpts = &opts

	if vm.Builtins == nil {
		vm.Builtins = NewBuiltins().Build()
	}

	if opts.Context == nil {
		opts.Context = context.Background()
	}

	if vm.ObjectConverters == nil {
		vm.ObjectConverters = NewObjectConverters()
	}

	if vm.ObjectToWriter == nil {
		vm.ObjectToWriter = DefaultObjectToWrite
	}

	if vm.ToRawStrHandler == nil {
		vm.ToRawStrHandler = vm.toRawStr
	}

	return vm
}

func (vm *VM) toRawStr(_ *VM, s Str) RawStr {
	return RawStr(s)
}

func (vm *VM) init(opts *RunOpts) error {
	if vm.bytecode == nil || vm.bytecode.Main == nil {
		return errors.New("invalid Bytecode")
	}
	// the function the run starts in (a program's main, the function a
	// sub-VM runs for an Invoker, RunCompiledFunction's)
	if err := vm.enterCompiled(vm.bytecode.Main); err != nil {
		return err
	}

	vm.Setup(SetupOpts{})

	vm.runFlags = opts.Flags
	if r := vm.pool.root; r == nil || r == vm {
		// the quota of the run: a run of the root starts it again (a run in
		// a run, a call from Go while it runs, goes on with it)
		if !vm.running {
			vm.allocLimit, vm.allocOn = opts.MaxAlloc, opts.MaxAlloc > 0
			atomic.StoreInt64(&vm.allocUsed, 0)
			atomic.StoreInt32(&vm.allocOver, 0)
		}
	} else {
		vm.allocOn = r.allocOn
	}
	vm.readFile = opts.ReadFile
	if vm.readFile == nil && vm.pool.root != nil && vm.pool.root != vm {
		// a VM of a run (a function invoked, a goroutine): the run's files
		// (its roots), never the disk instead
		vm.readFile = vm.pool.root.readFile
	}

	if opts.StdIn != nil {
		if s, _ := opts.StdIn.(*StackReader); s != nil {
			vm.StdIn = s
		} else {
			vm.StdIn = NewStackReader(opts.StdIn)
		}
	}
	if opts.StdOut != nil {
		if s, _ := opts.StdOut.(*StackWriter); s != nil {
			vm.StdOut = s
		} else {
			vm.StdOut = NewStackWriter(opts.StdOut)
		}
	}
	if opts.StdErr != nil {
		if s, _ := opts.StdErr.(*StackWriter); s != nil {
			vm.StdErr = s
		} else {
			vm.StdErr = NewStackWriter(opts.StdErr)
		}
	}

	if opts.ObjectToWriter != nil {
		vm.ObjectToWriter = opts.ObjectToWriter
	}

	// Resize modules cache or create it if not exists.
	// Note that REPL can set module cache before running, don't recreate it add missing indexes.
	if diff := vm.bytecode.NumModules - len(vm.modulesCache); diff > 0 {
		for i := 0; i < diff; i++ {
			vm.modulesCache = append(vm.modulesCache, nil)
		}
	}

	vm.initGlobals(opts.Globals)
	vm.initEnv(opts.Env)
	vm.resetState(opts.Args, opts.NamedArgs)

	return nil
}

// ReadFile reads the file of path as the builtins read one (gad.parseFile):
// through the run's ReadFile (RunOpts: its roots), else from disk.
func (vm *VM) ReadFile(path string) ([]byte, error) {
	if vm != nil && vm.readFile != nil {
		return vm.readFile(path)
	}
	return os.ReadFile(path)
}

func (vm *VM) initEnv(env *Env) {
	if env == nil {
		env = NewEnv(nil)
	}
	vm.env = env
}

// Env returns the VM's current environment variable table (the `env` keyword),
// creating an empty one on demand.
func (vm *VM) Env() *Env {
	if vm.env == nil {
		vm.env = NewEnv(nil)
	}
	return vm.env
}

// SetEnv replaces the VM's current environment table. Used by Env.Enter / .Exit
// to fork and restore the env around a `with env { … }` block.
func (vm *VM) SetEnv(env *Env) { vm.env = env }

func (vm *VM) initAndRun(opts *RunOpts) (_ Object, err error) {
	if err = vm.init(opts); err != nil {
		return
	}

	// Mark the loop as running so VM.Call routes in-VM calls through a same-VM
	// sub-run (no fork). Restore the previous value so nested runs stay marked.
	prevRunning := vm.running
	vm.running = true
	defer func() { vm.running = prevRunning }()

	for run := true; run; {
		run = vm.safeRun()
	}

	if vm.err != nil {
		// the quota spent: that, whatever the error the abort met (a builtin's
		// call wraps it)
		if vm.allocOn && vm.abortErr() == ErrAllocLimit {
			return nil, ErrAllocLimit
		}
		return nil, vm.err
	}

	if vm.sp < stackSize {
		if vv, ok := vm.stack[vm.sp-1].(*ObjectPtr); ok {
			return Val(*vv.Value, nil)
		}
		return Val(vm.stack[vm.sp-1], nil)
	}
	return nil, ErrStackOverflow
}

func (vm *VM) initGlobals(globals IndexGetSetter) {
	if globals == nil {
		globals = Dict{}
	}
	vm.globals = globals
}

func (vm *VM) initLocals(args Array, namedArgs *NamedArgs) {
	vm.sp = 0
	vm.initLocalsOfFunc(vm.bytecode.Main, args, namedArgs)
}

func (vm *VM) initLocalsOfFunc(main *CompiledFunction, args Array, namedArgs *NamedArgs) {
	numParams := main.Params.len
	numNamedParams := main.NamedParams.len
	locals := vm.stack[vm.sp : vm.sp+main.NumLocals]

	// fix num reveived args < num expected args
	if diff := numParams - len(args); diff > 0 {
		if main.Params.Var() {
			diff--
		}
		for ; diff > 0; diff-- {
			args = append(args, Nil)
		}
	}

	// a named param's slot not set yet: `no` when not given (a run that goes
	// on from an Eval keeps what the slot already holds)
	var freshNamed []bool
	if numNamedParams > 0 {
		freshNamed = make([]bool, numNamedParams)
		for i := range freshNamed {
			if j := numParams + i; j < len(locals) {
				freshNamed[i] = locals[j] == nil
			}
		}
	}

	for i := 0; i < main.NumLocals; i++ {
		if locals[i] == nil {
			locals[i] = Nil
		}
	}

	if numParams <= 0 && numNamedParams <= 0 {
		return
	}

	if len(args) < numParams {
		if main.Params.Var() {
			locals[numParams-1] = Array{}
		}
		copy(locals, args)
		return
	}

	if main.Params.Var() {
		locals[numParams-1] = args[numParams-1:]
	} else if numParams > 0 {
		locals[numParams-1] = args[numParams-1]
	}

	if numParams > 0 {
		copy(locals, args[:numParams-1])
	}

	if numNamedParams > 0 {
		if main.NamedParams.variadic {
			locals[numParams+numNamedParams-1] = namedArgs
			for i, p := range main.NamedParams.Items[:numNamedParams-1] {
				setNamedLocal(locals, numParams+i, freshNamed[i], namedArgs, p.Name)
			}
		} else {
			for i, p := range main.NamedParams.Items {
				setNamedLocal(locals, numParams+i, freshNamed[i], namedArgs, p.Name)
			}
		}
	}

	vm.sp += main.NumLocals
}

func (vm *VM) initCurrentFrame(args Args, named *NamedArgs) {
	if named == nil {
		named = NewNamedArgs()
	}

	vm.initLocals(args.Values(), named)

	// initialize frame and pointers
	vm.curInsts = vm.bytecode.Main.Instructions
	vm.curFrame = &(vm.frames[0])
	vm.curFrame.fn = vm.bytecode.Main
	vm.curFrame.args = args
	vm.curFrame.namedArgs = named

	if vm.curFrame.fn.Free != nil {
		// Assign free variables if exists in compiled function.
		// This is required to run compiled functions returned from VM using RunCompiledFunction().
		vm.curFrame.freeVars = vm.curFrame.fn.Free
	}

	vm.curFrame.errHandlers = nil
	vm.curFrame.basePointer = 0
	vm.sp = vm.curFrame.fn.NumLocals
	vm.ip = -1
}

func (vm *VM) clearCurrentFrame() {
	vm.curFrame.defers = nil
	vm.curFrame.freeVars = nil
	vm.curFrame.fn = nil
	vm.curFrame.errHandlers = nil
	vm.curFrame.args = nil
	vm.curFrame.namedArgs = nil
	vm.curFrame.boundary = false
}

// checkReturn checks what the current function is about to return — the
// variable `return = x` bound, else the top of the stack — against the type
// it declares.
func (vm *VM) checkReturn() error {
	fn := vm.curFrame.fn
	if res := fn.Return; res != nil {
		return fn.ValidateReturn(vm, *res.Value)
	}
	return fn.ValidateReturn(vm, vm.stack[vm.sp-1])
}

func (vm *VM) finalizeFrame(result *Object) {
	for _, f := range vm.curFrame.defers {
		f(result)
	}
	vm.clearCurrentFrame()
}

func (vm *VM) handlePanic(r any) {
	if vm.sp < stackSize && vm.frameIndex <= frameSize && vm.err == nil {
		if err := vm.throwGenErr(fmt.Errorf("%v", r)); err != nil {
			vm.err = err
			gostack := debugStack()
			if vm.err != nil {
				vm.err = fmt.Errorf("panic: %v %w\nGo Stack:\n%s",
					r, vm.err, gostack)
			}
		}
		return
	}

	gostack := debugStack()

	if vm.err != nil {
		vm.err = fmt.Errorf("panic: %v error: %w\nGo Stack:\n%s",
			r, vm.err, gostack)
		return
	}
	vm.err = fmt.Errorf("panic: %v\nGo Stack:\n%s", r, gostack)
}

func (vm *VM) GetSymbolValue(symbol *SymbolInfo) (value Object, err error) {
	switch symbol.Scope {
	case ScopeGlobal:
		index := vm.constants[symbol.Index]
		value, err = Val(vm.globals.IndexGet(vm, index))
	case ScopeLocal:
		value = vm.stack[vm.curFrame.basePointer+symbol.Index]
		if v, ok := value.(*ObjectPtr); ok {
			value = *v.Value
		}
	case ScopeBuiltin:
		value = vm.Builtins.Get(BuiltinType(symbol.Index))
	case ScopeFree:
		value = *vm.curFrame.freeVars[symbol.Index].Value
	case ScopeConstant:
		value = vm.constants[symbol.Index]
	}
	return
}

func (vm *VM) ModuleFromIndex(index int) *Module {
	return vm.modulesCache[index]
}

func (vm *VM) CurrentModuleSpec() *ModuleSpec {
	return vm.curFrame.fn.module
}

// currentSourceName reports the innermost active source name: the top `include`
// entry if any, otherwise the current module's URL (the pre-include `@file`).
func (vm *VM) currentSourceName() string {
	if n := len(vm.sourceStack); n > 0 {
		return vm.sourceStack[n-1].Name()
	}
	return vm.CurrentModuleSpec().URL
}

// sourceFiles returns the read-only source stack for `@files`: the current
// module (as its own entry) at the base, followed by each active `include`
// entry, innermost last.
func (vm *VM) sourceFiles() Array {
	arr := make(Array, 0, len(vm.sourceStack)+1)
	spec := vm.CurrentModuleSpec()
	base := spec.URL
	if base == "" {
		base = spec.Name
	}
	arr = append(arr, SourceName(base))
	for _, e := range vm.sourceStack {
		arr = append(arr, e)
	}
	return arr
}

func (vm *VM) CurrentModule() *Module {
	return vm.modulesCache[vm.CurrentModuleSpec().Index]
}

func (vm *VM) ModuleByIndex(ix int) *Module {
	return vm.constants[ix].(*Module)
}

func (vm *VM) xIndexGet(numSel int, target Object, getPtr bool) (value Object, null, abort bool) {
	value = Nil

	for ; numSel > 0; numSel-- {
		ptr := vm.sp - numSel
		index := vm.stack[ptr]
		vm.stack[ptr] = nil
		if ig, _ := target.(IndexGetter); ig != nil {
			var (
				v   Object
				err error
				typ bool
			)
			// `inst.name[A, B]`: a generic method or property, bound (issue #23)
			if numSel > 1 {
				if ci, ok := target.(*ClassInstance); ok {
					if name, ok := index.(Str); ok {
						if types := vm.stack[ptr+1]; !isStr(types) {
							if v, typ, err = ci.indexGetTyped(vm, string(name), types); typ {
								vm.stack[ptr+1] = nil
								numSel--
							}
						}
					}
				}
			}
			if !typ {
				v, err = Val(ig.IndexGet(vm, index))
			}
			if err != nil {
				switch err {
				case ErrNotIndexable:
					err = ErrNotIndexable.NewError(target.Type().Name())
				case ErrIndexOutOfBounds:
					err = ErrIndexOutOfBounds.NewError(index.ToString())
				}
				if err = vm.throwGenErr(err); err != nil {
					vm.err = err
					abort = true
					return
				}
				null = true
				return
			}
			// Delegate to a stored property's getter (unless a raw pointer was
			// requested or the container opts out — Array / ClassInstance).
			if !getPtr {
				if p, ok := v.(*Prop); ok && delegatesProps(ig) {
					if v, err = vm.Call(p, Args{}, nil); err != nil {
						if err = vm.throwGenErr(err); err != nil {
							vm.err = err
							abort = true
							return
						}
						null = true
						return
					}
				}
			}
			target = v
			value = v
		} else {
			if err := vm.throwGenErr(ErrNotIndexable.NewError(target.Type().Name())); err != nil {
				vm.err = err
				abort = true
				return
			}
			null = true
			return
		}
	}

	return
}

func (vm *VM) xAddMethod(numSel, numFuncs int, override bool, target Object) (value Object, null, abort bool) {
	value = Nil
	var err error

	// overrideArgs carries `override=true` so a duplicate method signature
	// replaces the existing one instead of erroring (see `met override …`).
	var overrideArgs NamedArgs
	if override {
		overrideArgs = *NewNamedArgs(KeyValueArray{{K: Str("override"), V: True}})
	}

	if numSel == 0 {
		args := make(Array, numFuncs+1)
		args[0] = target

		for i := 1; numFuncs > 0; numFuncs-- {
			ptr := vm.sp - numFuncs
			args[i] = vm.stack[ptr]
			vm.stack[ptr] = nil
			i++
		}

		value, err = BuiltinAddMethodFunc(Call{VM: vm, Args: Args{args}, NamedArgs: overrideArgs})
	} else {
		var (
			dot   Object
			index Object
		)

		for ; numSel > 0; numSel-- {
			ptr := vm.sp - numFuncs - numSel
			index = vm.stack[ptr]
			vm.stack[ptr] = nil
			switch ig := target.(type) {
			case IndexGetter:
				switch ig.(type) {
				case IndexMethodAdder:
					if numSel == 1 {
						dot = ig
						goto add
					}
				}
				v, err := Val(ig.IndexGet(vm, index))
				if err != nil {
					switch err {
					case ErrNotIndexable:
						err = ErrNotIndexable.NewError(target.Type().Name())
					case ErrIndexOutOfBounds:
						err = ErrIndexOutOfBounds.NewError(index.ToString())
					}
					if err = vm.throwGenErr(err); err != nil {
						vm.err = err
						abort = true
						return
					}
					null = true
					return
				}
				dot = target
				target = v
				value = v
			default:
				if err := vm.throwGenErr(ErrNotIndexable.NewError(target.Type().Name())); err != nil {
					vm.err = err
					abort = true
					return
				}
				null = true
				return
			}
		}

	add:
		args := make(Array, numFuncs+1)
		args[0] = dot

		for i := 1; numFuncs > 0; numFuncs-- {
			ptr := vm.sp - numFuncs
			args[i] = vm.stack[ptr]
			vm.stack[ptr] = nil
			i++
		}

		var module *ModuleSpec
		if mg, _ := value.(ModuleGetter); mg != nil {
			module = mg.GetModule()
		}
		c := Call{VM: vm, Args: Args{args}, NamedArgs: overrideArgs}
		switch t := dot.(type) {
		case IndexMethodAdder:
			if IsProcessObject(dot) {
				// the process's (every VM's): never changed by a VM's program
				err = ErrNotIndexAssignable.NewError(dot.ToString())
				goto done
			}
			args[0] = index
			value, err = t.AddMethodIndex(c)
		case IndexSetter:
			if adder, _ := value.(MethodAdder); adder == nil {
				f := NewFunc(index.ToString(), module)
				args[0] = f
				if value, err = BuiltinAddMethodFunc(Call{VM: vm, Args: Args{Array{f, value}}, NamedArgs: overrideArgs}); err != nil {
					goto done
				}
			}
			if value, err = BuiltinAddMethodFunc(c); err == nil {
				err = t.IndexSet(vm, index, value)
			}
		default:
			err = ErrNotIndexAssignable.NewError(dot.Type().Name())
		}
	}

done:
	if err != nil {
		if err := vm.throwGenErr(ErrNotIndexable.NewError(target.Type().Name())); err != nil {
			vm.err = err
			abort = true
			return
		}
		null = true
		return
	}
	return
}

func (vm *VM) xOpSetupTry() {
	catch := int(vm.curInsts[vm.ip+2]) | int(vm.curInsts[vm.ip+1])<<8
	finally := int(vm.curInsts[vm.ip+4]) | int(vm.curInsts[vm.ip+3])<<8

	ptrs := errHandler{
		sp:      vm.sp,
		catch:   catch,
		finally: finally,
	}

	if vm.curFrame.errHandlers == nil {
		vm.curFrame.errHandlers = &errHandlers{
			handlers: []errHandler{ptrs},
		}
	} else {
		vm.curFrame.errHandlers.handlers = append(
			vm.curFrame.errHandlers.handlers, ptrs)
	}

	vm.ip += 4
}

func (vm *VM) xOpSetupCatch() {
	value := Nil
	errHandlers := vm.curFrame.errHandlers

	if errHandlers.hasHandler() {
		// set 0 to last catch position
		hdl := errHandlers.last()
		hdl.catch = 0

		if errHandlers.err != nil {
			value = errHandlers.err
			errHandlers.err = nil
		}
	}

	vm.stack[vm.sp] = value
	vm.sp++
	// Either OpSetLocal or OpPop is generated by compiler to handle error
}

func (vm *VM) xOpSetupFinally() {
	errHandlers := vm.curFrame.errHandlers

	if errHandlers.hasHandler() {
		hdl := errHandlers.last()
		hdl.catch = 0
		hdl.finally = 0
	}
}

func (vm *VM) xOpThrow() error {
	op := vm.curInsts[vm.ip+1]
	vm.ip++

	switch op {
	case 0: // system
		errHandlers := vm.curFrame.errHandlers
		if errHandlers.hasError() {
			errHandlers.pop()
			// do not put position info to error for re-throw after finally.
			if err := vm.throw(errHandlers.err, true); err != nil {
				return err
			}
		} else if pos := errHandlers.hasReturnTo(); pos > 0 {
			// go to OpReturn if it is set
			handler := errHandlers.last()
			errHandlers.pop()
			handler.returnTo = 0

			if vm.sp >= handler.sp {
				for i := vm.sp; i >= handler.sp; i-- {
					vm.stack[i] = nil
				}
			}
			vm.sp = handler.sp
			vm.ip = pos - 1
		} else if h := errHandlers.last(); h != nil && h.catch == 0 && h.finally == 0 {
			// A finalized handler with no error and no pending return: discard
			// it so an enclosing finalizer is not shadowed by it. This matters
			// for a nested try inside a finally: without popping, the nested
			// (spent) handler would hide the outer handler's pending returnTo and
			// a `return` value would be lost on the way out of the finally.
			errHandlers.pop()
		}
	case 1: // user
		obj := vm.stack[vm.sp-1]
		vm.stack[vm.sp-1] = nil
		vm.sp--

		if err := vm.throw(vm.newErrorFromObject(obj), false); err != nil {
			return err
		}
	default:
		return fmt.Errorf("wrong operand for OpThrow:%d", op)
	}

	return nil
}

func (vm *VM) SourcePos() source.FilePos {
	p := vm.getSourcePos()
	return source.MustFilePosition(vm.bytecode.FileSet.File(p), p)
}

func (vm *VM) throwGenErr(err error) error {
	if e, ok := err.(*RuntimeError); ok {
		if e.fileSet == nil {
			e.fileSet = vm.bytecode.FileSet
		}
		return vm.throw(e, true)
	} else if e, ok := err.(*Error); ok {
		return vm.throw(vm.newError(e), false)
	}

	return vm.throw(vm.newErrorFromError(err), false)
}

func (vm *VM) throw(err *RuntimeError, noTrace bool) error {
	if !noTrace {
		err.addTrace(vm.getSourcePos())
	}

	// firstly check our frame has error handler
	if vm.curFrame.errHandlers.hasHandler() {
		return vm.handleThrownError(vm.curFrame, err)
	}

	// A boundary frame (a same-VM sub-run started from Go by VM.Call, e.g. a
	// ComputedValue or an iterator callback) is the bottom of the nested loop:
	// the frames below it belong to the OUTER loop, suspended in the Go call that
	// started the sub-run. The error must not be caught there from inside the
	// nested loop — that would resume the outer frame's catch in the wrong loop
	// and desynchronise the Go call stack (an extra loop iteration, then a nil
	// dereference on return). Stop here: the nested loop exits with the error,
	// VM.Call restores the outer loop state and returns it to its Go caller, and
	// the outer loop throws it again from the right frame.
	if vm.curFrame.boundary {
		return err
	}

	// find previous frames having error handler
	var frame *frame
	index := vm.frameIndex - 2

	for index >= 0 {
		f := &(vm.frames[index])
		err.addTrace(getFrameSourcePos(f))
		if f.errHandlers.hasHandler() {
			frame = f
			break
		}
		if f.boundary {
			// the sub-run's boundary frame, without a handler: stop (see above).
			return err
		}
		f.freeVars = nil
		f.fn = nil
		f.args = nil
		f.namedArgs = nil
		index--
	}

	if frame == nil || index < 0 {
		// not handled, exit
		return err
	}

	vm.frameIndex = index + 1

	if e := vm.handleThrownError(frame, err); e != nil {
		return e
	}

	vm.curFrame = frame
	vm.curFrame.fn = frame.fn
	vm.curInsts = frame.fn.Instructions

	return nil
}

func (vm *VM) handleThrownError(frame *frame, err *RuntimeError) error {
	frame.errHandlers.err = err
	handler := frame.errHandlers.last()

	// if we have catch>0 goto catch else follow finally (one of them must be set)
	if handler.catch > 0 {
		vm.ip = handler.catch - 1
	} else if handler.finally > 0 {
		vm.ip = handler.finally - 1
	} else {
		frame.errHandlers.pop()
		return vm.throw(err, false)
	}

	if vm.sp >= handler.sp {
		for i := vm.sp; i >= handler.sp; i-- {
			vm.stack[i] = nil
		}
	}

	vm.sp = handler.sp
	return nil
}

func (vm *VM) xOpCallName() (err error) {
	var (
		numArgs     = int(vm.curInsts[vm.ip+1])
		flags       = OpCallFlag(vm.curInsts[vm.ip+2]) // 0 or 1
		basePointer = vm.sp - numArgs - 1
		kwCount     int
		expandArgs  int
	)

	if flags.Has(OpCallFlagVarArgs) {
		expandArgs++
	}
	if flags.Has(OpCallFlagNamedArgs) {
		kwCount++
		basePointer--
	}
	if flags.Has(OpCallFlagNamedArgsVar) {
		kwCount++
		basePointer--
	}

	name := vm.stack[vm.sp-1]
	obj := vm.stack[basePointer-1]

	vm.sp--
	vm.stack[vm.sp] = nil

	if nameCaller, ok := obj.(NameCallerObject); ok {
		c := Call{
			VM:   vm,
			Args: []Array{nil},
		}

		if flags.Has(OpCallFlagVarArgs) {
			switch t := vm.stack[basePointer+numArgs-1].(type) {
			case Array:
				c.Args = append(c.Args, t)
			default:
				var values Object
				if values, err = vm.Builtins.Call(BuiltinValues, Call{VM: vm, Args: Args{Array{t}}}); err != nil {
					return
				}
				c.Args = append(c.Args, values.(Array))
			}
		}

		if flags.Has(OpCallFlagNamedArgs) || flags.Has(OpCallFlagNamedArgsVar) {
			if c.NamedArgs, err = vm.getCalledNamedArgs(flags); err != nil {
				return
			}
		}

		c.Args[0] = vm.stack[vm.sp-numArgs-kwCount : vm.sp-expandArgs-kwCount]
		ret, err := Val(nameCaller.CallName(name.ToString(), c))
		for i := 0; i < numArgs+kwCount; i++ {
			vm.sp--
			vm.stack[vm.sp] = nil
		}
		if err != nil {
			return err
		}

		vm.stack[vm.sp-1] = ret
		vm.ip += 2
		return nil
	}

	var v Object
	if ig, _ := obj.(IndexGetter); ig != nil {
		if v, err = Val(ig.IndexGet(vm, name)); err != nil {
			return
		}
	} else {
		return ErrNotIndexable
	}

	vm.stack[vm.sp-numArgs-kwCount-1] = v
	return vm.xOpCallAny(v, numArgs, flags)
}

func (vm *VM) xOpCall() error {
	numArgs := int(vm.curInsts[vm.ip+1])
	flags := OpCallFlag(vm.curInsts[vm.ip+2])
	kwCount := 0
	if flags.Has(OpCallFlagNamedArgs) {
		kwCount++
	}
	if flags.Has(OpCallFlagNamedArgsVar) {
		kwCount++
	}
	callee := vm.stack[vm.sp-numArgs-kwCount-1]
	return vm.xOpCallAny(callee, numArgs, flags)
}

func (vm *VM) xOpInitModule() (err error) {
	numArgs := int(vm.curInsts[vm.ip+1])
	flags := OpCallFlag(vm.curInsts[vm.ip+2])
	kwCount := 0
	if flags.Has(OpCallFlagNamedArgs) {
		kwCount++
	}
	if flags.Has(OpCallFlagNamedArgsVar) {
		kwCount++
	}
	ptr := &vm.stack[vm.sp-numArgs-kwCount-1]
	module := (*ptr).(*Module)

	// a module with a Go init (issue #17): its gad part, then the init
	if module.Spec.GoInit != nil {
		if numArgs > 0 || kwCount > 0 {
			return ErrType.NewErrorf("module %s: takes no init arguments", module.Spec.Name)
		}
		if cf := module.Spec.InitCompiledFunc; cf != nil {
			if _, err = vm.callCompiledInline(cf, Args{}, NewNamedArgs(), false); err != nil {
				return
			}
		}
		if err = vm.runGoInit(module); err != nil {
			return
		}
		vm.ip += 2
		return
	}

	curFrame := vm.curFrame

	if err = vm.xOpCallAny(module.Spec.InitFunc(module), numArgs, flags); err != nil {
		return
	}

	if vm.curFrame != curFrame {
		newFrame := vm.curFrame
		newFrame.Defer(func(ret *Object) {
			*ret = module
		})
		module.Params.Positional = Copy(newFrame.args.Values())
		module.Params.Named = newFrame.namedArgs.Join()
	} else {
		*ptr = module
	}

	return err
}

func (vm *VM) xOpCallAny(callee Object, numArgs int, flags OpCallFlag) error {
do:
	switch t := callee.(type) {
	case *CompiledFunction:
		return vm.xOpCallCompiled(t, numArgs, flags)
	case RawCallerWithMethods:
		if !t.HasCallerMethods() {
			// a type without a constructor has no caller: its own error
			if c := t.Caller(); c != nil {
				callee = c
				goto do
			}
		}
	}
	return vm.xOpCallObject(callee, numArgs, flags)
}

// storeArgs copies args into the frame's inline buffer (frames are pooled, so
// this does not heap-allocate) and returns the buffer slice. It always copies —
// never returning the caller's args — so the caller's args value can stay
// stack-allocated instead of escaping to the heap.
func storeArgs(buf *[3]Array, args Args) Args {
	n := copy(buf[:], args)
	return buf[:n]
}

func (vm *VM) xOpCallCompiled(cfunc *CompiledFunction, numArgs int, flags OpCallFlag) (err error) {
	if err = vm.enterCompiled(cfunc); err != nil {
		return
	}
	var (
		basePointer = vm.sp - numArgs
		numLocals   = cfunc.NumLocals
		numParams   = cfunc.Params.len
		namedParams NamedArgs
		args        = Args{nil, nil}
	)

	if flags.Has(OpCallFlagNamedArgs) {
		basePointer--
	}

	if flags.Has(OpCallFlagNamedArgsVar) {
		basePointer--
	}

	args[0] = vm.stack[basePointer : basePointer+numArgs]

	if flags.Has(OpCallFlagNamedArgs) || flags.Has(OpCallFlagNamedArgsVar) {
		if namedParams, err = vm.getCalledNamedArgs(flags); err != nil {
			return
		}
		if !cfunc.NamedParams.variadic && namedParams.sources != nil {
			if err := namedParams.CheckNamesFromSet(cfunc.NamedParamsMap); err != nil {
				return err
			}
		}
	}

	if flags.Has(OpCallFlagVarArgs) {
		var (
			arrSize  int
			vargs    = vm.stack[basePointer+numArgs-1]
			vargsArr Array
		)
		args[0] = args[0][:numArgs-1]
		if arr, ok := vargs.(Array); ok {
			arrSize = len(arr)
			vargsArr = arr
		} else {
			if vargsArr, err = ValuesOf(vm, vargs, &NamedArgs{}); err != nil {
				return
			}
			arrSize = len(vargsArr)
		}

		if cfunc.Params.Var() {
			if numArgs < numParams {
				// f := func(a, *b) {}
				// f(*[1]) || f(*[1, 2])
				if arrSize+numArgs < numParams {
					// f := func(a, *b) {}
					// f(*[])
					return ErrWrongNumArguments.NewError(
						wantGEqXGotY(numParams-1, arrSize+numArgs-1),
					)
				}
				tempBuf := make(Array, 0, arrSize+numArgs)
				tempBuf = append(tempBuf,
					vm.stack[basePointer:basePointer+numArgs-1]...)
				tempBuf = append(tempBuf,
					vargsArr...)
				copy(vm.stack[basePointer:], tempBuf[:numParams-1])
				arr := tempBuf[numParams-1:]
				args = append(args, arr)
				vm.stack[basePointer+numParams-1] = append(Array{}, arr...)
			} else if numArgs > numParams {
				// f := func(a, *b) {} -> a == 1  b == [2, 3]
				// f(1, 2, *[3])
				arr := append(Array{},
					vm.stack[basePointer+numParams-1:basePointer+numArgs-1]...)
				arr = append(arr, vargsArr...)
				args[0] = arr
				vm.stack[basePointer+numParams-1] = arr
			}
		} else {
			if arrSize+numArgs-1 != numParams {
				// f := func(a, b) {}
				// f(1, *[2, 3, 4])
				return ErrWrongNumArguments.NewError(
					wantEqXGotY(numParams, arrSize+numArgs-1),
				)
			}
			// f := func(a, b) {}
			// f(*[1, 2])
			args[1] = vargsArr
			copy(vm.stack[basePointer+numArgs-1:], vargsArr)
		}
	} else {
		args[0] = vm.stack[basePointer : basePointer+numArgs]

		if !cfunc.Params.Var() {
			if numArgs != numParams {
				return ErrWrongNumArguments.NewError(
					wantEqXGotY(numParams, numArgs),
				)
			}
		} else {
			if numArgs < numParams-1 {
				// f := func(a, *b) {}
				// f()
				return ErrWrongNumArguments.NewError(
					wantGEqXGotY(numParams-1, numArgs),
				)
			}
			if numArgs == numParams-1 {
				// f := func(a, *b) {} // a==1 b==[]
				// f(1)
				vm.stack[basePointer+numArgs] = Array{}
			} else {
				// f := func(a, *b) {} // a == 1  b == [] // a == 1  b == [2, 3]
				// f(1, 2) // f(1, 2, 3)
				args[0] = vm.stack[basePointer : basePointer+cfunc.Params.len-1]
				arr := append(Array{}, vm.stack[basePointer+numParams-1:basePointer+numArgs]...)
				vm.stack[basePointer+numParams-1] = arr
				args[1] = arr
			}
		}
	}

	if cfunc.NamedParams.len > 0 {
		var (
			i int
			l = cfunc.NamedParams.len
		)

		if cfunc.NamedParams.variadic {
			l--
		}

		for ; i < l; i++ {
			np := cfunc.NamedParams.Items[i]
			vm.stack[basePointer+numParams+i] = namedParamOf(&namedParams, np.Name)
		}
		// define var namedArgs
		if cfunc.NamedParams.variadic {
			nv := namedParams
			vm.stack[basePointer+numParams+i] = &nv
		}
	} else {
		for i := numParams; i < numLocals; i++ {
			vm.stack[basePointer+i] = Nil
		}
	}

	// a generic function called without type arguments: bound to the types
	// of the arguments (issue #23)
	if len(cfunc.TypeParams) > 0 && !cfunc.typesBound {
		if cfunc, err = cfunc.inferTypes(vm, args); err != nil {
			return
		}
	}

	if vm.noValidateParams {
		// A safe-args inline call (VM.Call from an already-validated dispatch, e.g.
		// a bound method) skips re-validation; consume the one-shot flag.
		vm.noValidateParams = false
	} else if err = cfunc.ValidateParamTypes(vm, args); err != nil {
		return
	}

	// test if it's tail-call
	if cfunc == vm.curFrame.fn { // recursion
		nextOp := Opcode(vm.curInsts[vm.ip+2+1])
		if nextOp == OpCheckReturn {
			// the callee is this very function: it checks what it returns
			// against the same type
			nextOp = Opcode(vm.curInsts[vm.ip+2+2])
		}
		if nextOp == OpReturn ||
			(nextOp == OpPop && OpReturn == Opcode(vm.curInsts[vm.ip+2+2])) {
			curBp := vm.curFrame.basePointer
			args = args.Copy().(Args)
			copy(vm.stack[curBp:curBp+cfunc.Params.len+cfunc.NamedParams.len], vm.stack[basePointer:])
			newSp := vm.sp - numArgs - 1
			if flags.Has(OpCallFlagNamedArgs) {
				newSp--
			}
			if flags.Has(OpCallFlagNamedArgsVar) {
				newSp--
			}

			for i := vm.sp; i >= newSp; i-- {
				vm.stack[i] = nil
			}

			vm.sp = newSp
			vm.ip = -1                    // reset ip to beginning of the frame
			vm.curFrame.errHandlers = nil // reset error handlers if any set
			vm.curFrame.namedBuf = namedParams
			vm.curFrame.namedArgs = &vm.curFrame.namedBuf
			vm.curFrame.args = storeArgs(&vm.curFrame.argsBuf, args)
			return nil
		}
	}
	frame := &(vm.frames[vm.frameIndex])
	vm.frameIndex++
	if vm.frameIndex > frameSize-1 {
		return ErrStackOverflow
	}
	frame.fn = cfunc
	frame.namedBuf = namedParams
	frame.namedArgs = &frame.namedBuf
	frame.args = storeArgs(&frame.argsBuf, args)
	frame.freeVars = cfunc.Free
	frame.errHandlers = nil
	// a sub-run left by an error leaves its mark on the frame, which is reused
	frame.boundary = false
	frame.basePointer = basePointer
	vm.curFrame.ip = vm.ip
	vm.curInsts = cfunc.Instructions
	vm.curFrame = frame
	vm.sp = basePointer + numLocals
	vm.ip = -1
	return nil
}

func (vm *VM) xOpCallObject(co_ Object, numArgs int, flags OpCallFlag) (err error) {
	if !Callable(co_) {
		return ErrNotCallable.NewError(co_.Type().Name())
	}

	var (
		co         = co_.(CallerObject)
		kwCount    int
		expandArgs int

		basePointer = vm.sp - numArgs
		args        Array
		namedArgs   NamedArgs
	)

	if flags.Has(OpCallFlagVarArgs) {
		expandArgs++
	}
	if flags.Has(OpCallFlagNamedArgs) {
		kwCount++
		basePointer--
	}

	if flags.Has(OpCallFlagNamedArgsVar) {
		kwCount++
		basePointer--
	}

	if flags.Has(OpCallFlagNamedArgs) || flags.Has(OpCallFlagNamedArgsVar) {
		if namedArgs, err = vm.getCalledNamedArgs(flags); err != nil {
			return
		}
	}

	args = vm.stack[basePointer : basePointer+numArgs-expandArgs]
	var vargs Array

	if expandArgs > 0 {
		if arr, ok := vm.stack[basePointer+numArgs-1].(Array); ok {
			vargs = arr
		} else if vargs, err = ValuesOf(vm, vm.stack[basePointer+numArgs-1], &NamedArgs{}); err != nil {
			return
		}
	}

	var (
		c      = Call{VM: vm, Args: Args{args, vargs}, NamedArgs: namedArgs}
		result Object
	)

	if result, err = DoCall(co, c); err != nil {
		return err
	}

	for i := 0; i < numArgs+kwCount; i++ {
		vm.sp--
		vm.stack[vm.sp] = nil
	}

	vm.stack[vm.sp-1] = result
	vm.ip += 2
	return nil
}

// xOpUnary applies a unary operator (`!`, `-`, `+`, `^`, `++`, `--`) to the top
// of the stack by dispatching through gad.unOp (BuiltinUnaryOperator), which
// routes to the operand's per-operator ObjectWith{Op}UnaryOperator method
// (op_api.go) and lets a `met gad.unOp(...)` override it.
func (vm *VM) xOpUnary() error {
	tok := token.Token(vm.curInsts[vm.ip+1])
	operand := vm.stack[vm.sp-1]

	value, err := vm.callUnaryOp(tok, operand)
	if err != nil {
		return err
	}

	vm.stack[vm.sp-1] = value
	vm.ip++
	return nil
}

func (vm *VM) xOpSliceIndex() error {
	obj := vm.stack[vm.sp-3]
	left := vm.stack[vm.sp-2]
	right := vm.stack[vm.sp-1]
	vm.stack[vm.sp-3] = nil
	vm.stack[vm.sp-2] = nil
	vm.stack[vm.sp-1] = nil
	vm.sp -= 3

	var objlen int
	var isbytes bool

	switch obj := obj.(type) {
	case Array:
		objlen = len(obj)
	case Str:
		objlen = len(obj)
	case Bytes:
		isbytes = true
		objlen = len(obj)
	case Slicer:
		objlen = obj.Length()
	default:
		return ErrType.NewError(obj.Type().Name(), "cannot be sliced")
	}

	var low int
	switch v := left.(type) {
	case *NilType:
		low = 0
	case Int:
		low = int(v)
	case Uint:
		low = int(v)
	case Char:
		low = int(v)
	default:
		return ErrType.NewError("invalid first index type", left.Type().Name())
	}

	var high int
	switch v := right.(type) {
	case *NilType:
		high = objlen
	case Int:
		high = int(v)
	case Uint:
		high = int(v)
	case Char:
		high = int(v)
	default:
		return ErrType.NewError("invalid second index type", right.Type().Name())
	}

	if low < 0 {
		low = objlen + low
	}

	if high < 0 {
		high = objlen + high
	}
	if isbytes {
		objlen = cap(obj.(Bytes))
	}

	if high == 0 && low > 0 {
		high = objlen
	}

	if low > high {
		return ErrInvalidIndex.NewError(fmt.Sprintf("[%d:%d]", low, high))
	}

	if low < 0 || high < 0 || high > objlen {
		return ErrIndexOutOfBounds.NewError(fmt.Sprintf("[%d:%d]", low, high))
	}

	switch obj := obj.(type) {
	case Array:
		vm.stack[vm.sp] = obj[low:high]
	case Str:
		vm.stack[vm.sp] = obj[low:high]
	case Bytes:
		vm.stack[vm.sp] = obj[low:high]
	case Slicer:
		vm.stack[vm.sp] = obj.Slice(low, high)
	}

	vm.sp++
	return nil
}

func (vm *VM) newError(err *Error) *RuntimeError {
	var fileset *source.FileSet
	if vm.bytecode != nil {
		fileset = vm.bytecode.FileSet
	}
	return &RuntimeError{Err: err, fileSet: fileset}
}

func (vm *VM) newErrorFromObject(object Object) *RuntimeError {
	switch v := object.(type) {
	case *RuntimeError:
		return v
	case *Error:
		return vm.newError(v)
	default:
		return vm.newError(&Error{Message: v.ToString()})
	}
}
func (vm *VM) newErrorFromError(err error) *RuntimeError {
	if v, ok := err.(Object); ok {
		return vm.newErrorFromObject(v)
	}
	return vm.newError(&Error{Message: err.Error(), Cause: err})
}

func (vm *VM) getSourcePos() source.Pos {
	if vm.curFrame == nil || vm.curFrame.fn == nil {
		return source.NoPos
	}
	return vm.curFrame.fn.SourcePos(vm.ip)
}

func (vm *VM) getCalledNamedArgs(flags OpCallFlag) (namedArgs NamedArgs, err error) {
	var (
		expand   = 0
		hasPairs = 0
	)

	if flags.Has(OpCallFlagNamedArgs) {
		hasPairs = 1
	}

	if flags.Has(OpCallFlagNamedArgsVar) {
		expand = 1
	}

	if hasPairs > 0 {
		if err = namedArgs.Add(vm.stack[vm.sp-expand-hasPairs]); err != nil {
			return
		}
	}

	if expand > 0 {
		if err = namedArgs.Add(vm.stack[vm.sp-expand]); err != nil {
			return
		}
	}

	return
}

type errHandler struct {
	sp       int
	catch    int
	finally  int
	returnTo int
}

type errHandlers struct {
	handlers []errHandler
	err      *RuntimeError
}

func (t *errHandlers) hasError() bool {
	return t != nil && t.err != nil
}

func (t *errHandlers) pop() bool {
	if t == nil || len(t.handlers) == 0 {
		return false
	}
	t.handlers = t.handlers[:len(t.handlers)-1]
	return true
}

func (t *errHandlers) last() *errHandler {
	if t == nil || len(t.handlers) == 0 {
		return nil
	}
	return &t.handlers[len(t.handlers)-1]
}

func (t *errHandlers) hasHandler() bool {
	return t != nil && len(t.handlers) > 0
}

func (t *errHandlers) findFinally(upto int) int {
	if t == nil {
		return 0
	}

start:
	index := len(t.handlers) - 1
	if index < upto || index < 0 {
		return 0
	}

	p := t.handlers[index].finally
	if p == 0 {
		t.pop()
		goto start
	}
	return p
}

func (t *errHandlers) hasReturnTo() int {
	if t.hasHandler() {
		return t.handlers[len(t.handlers)-1].returnTo
	}
	return 0
}

type frame struct {
	fn          *CompiledFunction
	freeVars    []*ObjectPtr
	ip          int
	basePointer int
	errHandlers *errHandlers
	args        Args
	namedArgs   *NamedArgs
	defers      []func(ret *Object)
	// boundary marks a frame pushed by VM.Call for a synchronous in-VM (same-VM,
	// no fork) call. When such a frame returns, the loop stops and hands control
	// back to VM.Call (see the OpReturn handlers) instead of popping to a parent.
	boundary bool
	// Inline, reused-per-frame storage so a plain call does not heap-allocate the
	// args slice or the NamedArgs each time (frames are pooled in vm.frames). The
	// args buffer holds up to 3 slots: the positional view, the var-args tail, and
	// one spare for the `f(a, *b)` merge case (see xOpCallCompiled).
	argsBuf  [3]Array
	namedBuf NamedArgs
}

func (f *frame) Defer(fn func(ret *Object)) {
	f.defers = append(f.defers, fn)
}

func getFrameSourcePos(frame *frame) source.Pos {
	if frame == nil || frame.fn == nil {
		return source.NoPos
	}
	ip := frame.ip
	return frame.fn.SourcePos(ip + 1)
}

func wantEqXGotY(x, y int) string {
	buf := make([]byte, 0, 20)
	buf = append(buf, "want="...)
	buf = strconv.AppendInt(buf, int64(x), 10)
	buf = append(buf, " got="...)
	buf = strconv.AppendInt(buf, int64(y), 10)
	return string(buf)
}

func wantGEqXGotY(x, y int) string {
	buf := make([]byte, 0, 20)
	buf = append(buf, "want>="...)
	buf = strconv.AppendInt(buf, int64(x), 10)
	buf = append(buf, " got="...)
	buf = strconv.AppendInt(buf, int64(y), 10)
	return string(buf)
}

// Ported from runtime/debug.Stack
func debugStack() []byte {
	buf := make([]byte, 1024)
	for {
		n := runtime.Stack(buf, false)
		if n < len(buf) {
			return buf[:n]
		}
		buf = make([]byte, 2*len(buf))
	}
}

type vmPool struct {
	mu   sync.Mutex
	root *VM
	vms  map[*VM]struct{}
}

func (v *vmPool) abort(vm *VM) {
	v.mu.Lock()
	defer v.mu.Unlock()

	for vm := range v.vms {
		vm.Abort()
	}
}

func (v *vmPool) acquire(cf *CompiledFunction, usePool bool) *VM {
	var vm *VM
	if usePool {
		vm = vmSyncPool.Get().(*VM)
	} else {
		vm = &VM{bytecode: &Bytecode{}}
	}
	return v.root.pool._acquire(vm, cf)
}

func (v *vmPool) _acquire(vm *VM, cf *CompiledFunction) *VM {
	v.mu.Lock()
	defer v.mu.Unlock()

	vm.bytecode.FileSet = v.root.bytecode.FileSet
	vm.bytecode.Constants = v.root.bytecode.Constants
	vm.bytecode.Pool = v.root.bytecode.Pool
	vm.bytecode.NumModules = v.root.bytecode.NumModules
	vm.bytecode.Modules = v.root.bytecode.Modules
	vm.bytecode.Main = cf
	vm.constants = v.root.bytecode.Constants
	// OpLoadModule reads the module specs from vm.modules (not the bytecode), so
	// a forked VM needs them too — without it an `import` inside an invoked
	// function (e.g. a `gad test` function) indexed an empty list.
	vm.modules = v.root.bytecode.Modules
	vm.modulesCache = v.root.modulesCache
	vm.pool = vmPool{
		root: v.root,
	}
	// a VM of the sync pool: no kill of its last tree (its root's is read)
	atomic.StoreInt64(&vm.killed, 0)
	// the root's quota of allocation (charged at the root)
	vm.allocOn = v.root.allocOn
	vm.noPanic = v.root.noPanic
	vm.SetupOpts = v.root.SetupOpts
	vm.ObjectToWriter = v.root.ObjectToWriter

	if v.vms == nil {
		v.vms = make(map[*VM]struct{})
	}
	v.vms[vm] = struct{}{}

	return vm
}

func (v *vmPool) release(vm *VM) {
	v.root.pool._release(vm)
}

func (v *vmPool) _release(vm *VM) {
	v.mu.Lock()
	delete(v.vms, vm)
	v.mu.Unlock()

	bc := vm.bytecode
	*bc = Bytecode{}
	*vm = VM{bytecode: bc}
	vmSyncPool.Put(vm)
}

func (v *vmPool) clear() {
	v.mu.Lock()
	defer v.mu.Unlock()

	for vm := range v.vms {
		delete(v.vms, vm)
	}
}

var vmSyncPool = sync.Pool{
	New: func() any {
		return &VM{
			bytecode: &Bytecode{},
		}
	},
}

// namedParamOf is the value of the named parameter name: what the call gave
// (`nil` included), else `no` — not given, or reset (`name=no`) —, which the
// default of the param replaces (`name ?!= default`, helperBuildKwargsStmts).
func namedParamOf(na *NamedArgs, name string) Object {
	if v := na.GetValueOrNil(name); v != nil {
		return v
	}
	return No
}

// setNamedLocal sets the slot i of the named param name: what the call gave,
// else `no` when the slot is fresh (else it keeps its value: an Eval going
// on).
func setNamedLocal(locals []Object, i int, fresh bool, na *NamedArgs, name string) {
	if v := na.GetValueOrNil(name); v != nil {
		locals[i] = v
	} else if fresh {
		locals[i] = No
	}
}

// isStr reports whether o is a Str.
func isStr(o Object) bool {
	_, ok := o.(Str)
	return ok
}

// ownBuiltins makes the VM's builtins its root's own table (a private copy
// of the shared one: StaticBuiltins.private), once; the copies by their
// originals (nil, the table its own already).
func (vm *VM) ownBuiltins() map[Object]Object {
	r := vm.rootVM()
	if vm.Builtins.owner == r {
		return nil
	}
	nb, copies := vm.Builtins.private(r)
	r.Builtins = nb
	vm.Builtins = nb
	return copies
}

// OwnObject is the object a change of the VM's program reaches (a method
// added, a static set): the VM's own — a builtin of its table first made
// its own (ownBuiltins: the shared table never changed, other VMs reading
// it at once), the target remapped to its copy —; an object of the process
// out of its table refused.
func (vm *VM) OwnObject(o Object) (Object, error) {
	if vm.Builtins.inHostDict(o) {
		return nil, ErrNotIndexAssignable.NewError(o.ToString() + ": of a host's dict, shared with every VM: never changed by a VM")
	}
	switch t := o.(type) {
	case *Type:
		return vm.OwnType(t)
	case *BuiltinObjType:
		o = vm.ResolveType(t)
	}
	switch o.(type) {
	case *BuiltinObjType, *BuiltinFunctionWithMethods, *Func, *BuiltinFunction, *Function:
		if vm.Builtins.owner != vm.rootVM() && vm.Builtins.holdsObject(o) {
			vm.ownBuiltins()
		}
		// an object of the table it was made of (one kept from before: l :=
		// len) is its copy here; one of it with none, refused (fail closed)
		if b := vm.Builtins; b.owner == vm.rootVM() && b.source != nil {
			if n, ok := b.copies[o]; ok {
				o = n
			} else if !b.holdsObject(o) && b.source.holdsObject(o) {
				return nil, ErrNotIndexAssignable.NewError(o.ToString() + ": of the table VMs share: never changed by a VM")
			}
		}
	}
	if IsProcessObject(o) {
		return nil, ErrNotIndexAssignable.NewError(o.ToString() +
			": of the process, every VM's (a VM changes its builtins' copies and its own objects)")
	}
	return o, nil
}

// OwnType is the VM's copy of the type t — made the first time the VM
// changes it (a method added, a static set or deleted): never a type other
// VMs share changed by one. Any type not the VM's own copy is taken as
// shared: held by the VM's builtins (a slot, a namespace's member), it is
// copied into the VM's own table (ownBuiltins) — typeof of an instance gives
// it (ResolveType), a copy is the type still (its origin: Equal, ===, the
// methods' keys) —; held outside them (a host's global, reflection's), it is
// refused (a copy nobody would read).
func (vm *VM) OwnType(t *Type) (*Type, error) {
	if vm == nil || vm.Builtins == nil || t == nil {
		return t, nil
	}
	r := t.root()
	if vm.Builtins.owner != vm.rootVM() {
		if !vm.Builtins.holds(t, r) && vm.Builtins.typeCopy(t) == nil {
			return nil, ErrNotIndexAssignable.NewError("type " + t.FullName() +
				": shared outside this VM's builtins (a host's): never changed by a VM")
		}
		if n, ok := vm.ownBuiltins()[t]; ok {
			// a copy of the shared table's: its copy in the VM's own
			return n.(*Type), nil
		}
	}
	b := vm.Builtins
	if b.owns(t) {
		return t, nil
	}
	if c := b.typeCopy(t); c != nil {
		return c, nil
	}
	if !b.holds(t, r) {
		return nil, ErrNotIndexAssignable.NewError("type " + t.FullName() +
			": shared outside this VM's builtins (a host's): never changed by a VM")
	}
	c := t.Copy().(*Type)
	c.origin = r
	b.typesMu.Lock()
	b.builtins.typeCopies[r] = c
	b.typesMu.Unlock()
	swap := func(d Dict) {
		for k, x := range d {
			if x == Object(t) || x == Object(r) {
				d[k] = c
			}
		}
	}
	tb := b.builtins
	for k, o := range tb.Objects {
		switch x := o.(type) {
		case *Type:
			if x == t || x == r {
				tb.Objects[k] = c
				if int(k) < len(tb.objects) {
					tb.objects[k] = c
				}
			}
		case Dict:
			// a host's dict: shared, never changed by a VM
			if isProcessKey(k) {
				swap(x)
			}
		case StdModuleData:
			swap(x.Vars)
			swap(x.Consts)
			swap(x.Funcs)
		case *StdModuleData:
			swap(x.Vars)
			swap(x.Consts)
			swap(x.Funcs)
		}
	}
	return c, nil
}

// foreign is the error of the function cf called by the VM, of another pool
// of constants (ErrForeignFunction).
func (vm *VM) foreign(cf *CompiledFunction) error {
	name := cf.FuncName
	if name == "" {
		name = "a function"
	}
	return ErrForeignFunction.NewError(name + " is of another program's constants than the one running " +
		"(compile the programs that share functions in one Session)")
}

// enterCompiled is the one gate of the core into a compiled function — the
// two ways it enters one: a frame pushed on the VM (xOpCallCompiled: a call,
// an inline call) and a run that starts in it (init: a program's main, a
// sub-VM's function for an Invoker or a builtin's caller,
// RunCompiledFunction) —: what entering cf requires is checked here only. Its
// pool of constants the VM's program's (ErrForeignFunction).
func (vm *VM) enterCompiled(cf *CompiledFunction) error {
	if cf.pool != 0 && cf.pool != vm.bytecode.Pool && vm.bytecode.Pool != 0 {
		return vm.foreign(cf)
	}
	return nil
}

// Foreign says the VM may not run cf: of another pool of constants than its
// program's (ErrForeignFunction) — the gate's check (enterCompiled), for a
// host.
func (vm *VM) Foreign(cf *CompiledFunction) error {
	if cf == nil || vm.bytecode == nil {
		return nil
	}
	return vm.enterCompiled(cf)
}
