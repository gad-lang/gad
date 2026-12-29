package gad

import (
	"context"
	"errors"
	"io"
)

type SetupOpts struct {
	ObjectConverters *ObjectConverters
	ToRawStrHandler  func(vm *VM, s Str) RawStr
	Context          context.Context
}

// RunFlags is a bitmask of per-run VM options (RunOpts.Flags). Zero is the
// default behaviour.
type RunFlags uint64

const (
	// RunFlagSkipReceiverTypeCheck disables the type check of the `this` receiver
	// on class-instance method and property calls. The receiver is typed (a class
	// method's `this` is its class; a mixin method's `this` is the mixin's
	// `@interface`) and normally verified — memoised on the root VM's interface-sat
	// cache, so the cost is a lookup after the first check. Set this flag to skip
	// even that on a hot path, when the receiver's shape is already trusted.
	RunFlagSkipReceiverTypeCheck RunFlags = 1 << iota
	// RunFlagSkipTypedArrayItemCheck disables the element-type check of typed
	// arrays (`type NAME []…`): items written by the constructor, an index set,
	// an append/`+=`/`+`/`++`, or converted by `arr ::> T`, are then trusted and
	// stored unchecked. Validation is on by default; set this flag on a hot path
	// whose data is already known to be well-typed.
	RunFlagSkipTypedArrayItemCheck
	// RunFlagSkipReturnTypeCheck disables the check of what a function returns
	// against the type its header declares (`func(…) <T>`): it is then trusted,
	// and returned as it is. Validation is on by default; set this flag on a
	// hot path whose code is already known to be correct.
	RunFlagSkipReturnTypeCheck
)

// Has reports whether every bit in f is set.
func (f RunFlags) Has(bit RunFlags) bool { return f&bit == bit }

type RunOpts struct {
	Globals        IndexGetSetter
	Args           Args
	NamedArgs      *NamedArgs
	StdIn          io.Reader
	StdOut         io.Writer
	StdErr         io.Writer
	ObjectToWriter ObjectToWriter
	// Env is the VM-scoped environment variable table reachable via the `env`
	// keyword. When nil an empty env is used.
	Env *Env
	// Flags are per-run VM options (see RunFlags).
	Flags RunFlags
	// MaxAlloc is the bytes a run may allocate, all of them — what was freed
	// counts too —, of the whole tree of VMs of the run (a function called
	// from Go, a method of a class); 0, no limit. Exceeded: the run aborted,
	// ErrAllocLimit (not caught by the script's try/catch). An estimate: 16
	// bytes a slot of an Object, the length of a text; charged where the
	// collections and texts grow and before the builtins of a size allocate
	// (repeat, strings.repeat…); a Go function charges by VM.Charge.
	MaxAlloc int64
	// ReadFile, when set, is how the builtins read a file (gad.parseFile):
	// the program's roots (gad-lang/gad#30: importers.FileSystem), a file
	// outside them refused. Nil: from disk as it is (a script of the CLI).
	ReadFile func(path string) ([]byte, error)
}

// Run runs VM and executes the instructions until the OpReturn Opcode or Abort call.
func (vm *VM) Run(args ...Object) (Object, error) {
	return vm.RunOpts(&RunOpts{Args: Args{args}})
}

// RunOpts runs VM and executes the instructions until the OpReturn Opcode or Abort call.
func (vm *VM) RunOpts(opts *RunOpts) (Object, error) {
	vm.mu.Lock()
	defer vm.mu.Unlock()

	return vm.initAndRun(opts)
}

// RunCompiledFunction runs given CompiledFunction as if it is Main function.
// Bytecode must be set before calling this method, because Fileset and Constants are copied.
func (vm *VM) RunCompiledFunction(
	f *CompiledFunction,
	args ...Object,
) (Object, error) {
	return vm.RunCompiledFunctionOpts(f, &RunOpts{Args: Args{args}})
}

func (vm *VM) safeRun() (rerun bool) {
	defer func() {
		if vm.noPanic {
			if r := recover(); r != nil {
				vm.handlePanic(r)
				rerun = vm.err == nil
				return
			}
		}
		vm.clearCurrentFrame()
	}()
	if vm.dbg != nil {
		vm.loopDebug()
	} else {
		vm.loop()
	}
	return
}

func (vm *VM) run() (Object, error) {
	for run := true; run; {
		run = vm.safeRun()
	}
	if vm.err != nil {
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

// RunCompiledFunctionOpts runs given CompiledFunction as if it is Main function.
// Bytecode must be set before calling this method, because Fileset and Constants are copied.
func (vm *VM) RunCompiledFunctionOpts(
	f *CompiledFunction,
	opts *RunOpts,
) (Object, error) {
	vm.mu.Lock()
	defer vm.mu.Unlock()

	if vm.bytecode == nil {
		return nil, errors.New("invalid Bytecode")
	}

	vm.bytecode = &Bytecode{
		Pool:       vm.bytecode.Pool,
		FileSet:    vm.bytecode.FileSet,
		Constants:  vm.constants,
		Main:       f,
		NumModules: vm.bytecode.NumModules,
		Modules:    vm.bytecode.Modules,
	}

	for i := range vm.stack {
		vm.stack[i] = nil
	}
	return vm.initAndRun(opts)
}
