package gad

import (
	"context"
	"errors"
)

// Invoker invokes a given callee object (either a CompiledFunction or any other
// callable object) with the given arguments.
//
// Invoker creates a new VM instance if the callee is a CompiledFunction,
// otherwise it runs the callee directly. Every Invoker call checks if the VM is
// aborted. If it is, it returns ErrVMAborted.
//
// Invoker is not safe for concurrent use by multiple goroutines.
//
// Acquire and Release methods are used to acquire and release a VM from the
// pool. So it is possible to reuse a VM instance for multiple CallWrapper calls.
// This is useful when you want to execute multiple functions in a single VM.
// For example, you can use Acquire and Release to execute multiple functions
// in a single VM instance.
// Note that you should call Release after Acquire, if you want to reuse the VM.
// If you don't want to use the pool, you can just call CallWrapper method.
// It is unsafe to hold a reference to the VM after Release is called.
// Using VM pool is about three times faster than creating a new VM for each
// CallWrapper call.
type Invoker struct {
	vm              *VM
	child           *VM
	callee          Object
	isCompiled      bool
	dorelease       bool
	validArgs       bool
	ctx             context.Context
	prepareHandlers []func(vm *VM)
}

// NewInvoker creates a new Invoker object.
func NewInvoker(vm *VM, callee Object) *Invoker {
	inv := &Invoker{vm: vm, callee: callee}
	_, inv.isCompiled = inv.callee.(*CompiledFunction)
	return inv
}

// WithContext binds a context to the Invoker. When the context is cancelled (for
// example a deadline from context.WithTimeout, or a context.WithCancel cancel)
// before the invoked function returns, the whole VM tree is aborted from the
// root, so the invoked CompiledFunction and every VM it spawned through nested
// invokers — which all fork into the same root pool — stop, and Invoke returns
// the context's error (context.DeadlineExceeded / context.Canceled). This is the
// intended guard against infinite loops and long-running invoked code.
//
// A nil or non-cancellable context (the default, or context.Background) adds no
// goroutine and no overhead: the callee runs inline as before.
func (inv *Invoker) WithContext(ctx context.Context) *Invoker {
	inv.ctx = ctx
	return inv
}

func (inv *Invoker) Prepare(f func(vm *VM)) {
	inv.prepareHandlers = append(inv.prepareHandlers, f)
}

func (inv *Invoker) PrepareHandlers() []func(vm *VM) {
	return inv.prepareHandlers
}

// Acquire acquires a VM from the pool.
func (inv *Invoker) Acquire() {
	inv.acquire(true)
}

func (inv *Invoker) ValidArgs(v bool) *Invoker {
	inv.validArgs = v
	return inv
}

func (inv *Invoker) acquire(usePool bool) {
	if !inv.isCompiled {
		inv.child = inv.vm
	}
	if inv.child != nil {
		return
	}

	inv.child = inv.vm.Fork(inv.callee.(*CompiledFunction), usePool)

	if usePool {
		inv.dorelease = true
	}
}

// Release releases the VM back to the pool if it was acquired from the pool.
func (inv *Invoker) Release() {
	if inv.child != nil && inv.dorelease {
		inv.child.pool.release(inv.child)
	}
	inv.child = nil
	inv.dorelease = false
}

// Invoke invokes the callee object with the given arguments.
func (inv *Invoker) Invoke(args Args, namedArgs *NamedArgs) (Object, error) {
	if cf, ok := inv.callee.(*CompiledFunction); ok {
		if err := inv.vm.Foreign(cf); err != nil {
			return Nil, err
		}
	}
	if inv.child == nil {
		inv.acquire(false)
	}
	if inv.child.Aborted() {
		return Nil, ErrVMAborted
	}

	inv.child.StdIn = inv.vm.StdIn
	inv.child.StdOut = inv.vm.StdOut
	inv.child.StdErr = inv.vm.StdErr

	for _, handler := range inv.prepareHandlers {
		handler(inv.child)
	}

	if inv.isCompiled {
		cf := inv.callee.(*CompiledFunction)
		if !inv.validArgs {
			if err := cf.ValidateParamTypes(inv.vm, args); err != nil {
				return nil, err
			}
		}
		child := inv.child
		ret, err := inv.runWatched(func() (Object, error) {
			return child.RunOpts(&RunOpts{Globals: inv.vm.globals, Args: args, NamedArgs: namedArgs, ReadFile: inv.vm.readFile})
		})
		if err != nil {
			// the Go calls that ran the function are in its trace
			recordGoFrames(err)
		}
		return ret, err
	}
	return inv.invokeObject(inv.callee, args)
}

// runWatched runs fn under the Invoker's context (see runWithContext).
func (inv *Invoker) runWatched(fn func() (Object, error)) (Object, error) {
	return runWithContext(inv.ctx, rootOf(inv.vm), fn)
}

// rootOf returns the root VM of vm's pool (vm itself if it is the root). The root
// tracks every forked descendant, so aborting it cascades to the whole tree.
func rootOf(vm *VM) *VM {
	if vm.pool.root != nil {
		return vm.pool.root
	}
	return vm
}

// runWithContext runs fn, aborting root — which cascades through the shared pool
// to every forked descendant (child, grandchild, …) — if ctx is cancelled before
// fn returns. It waits for fn's goroutine to unwind after aborting (so nothing
// runs on the VM once it returns) and reports ctx.Err() in place of ErrVMAborted.
// A nil or non-cancellable context runs fn inline with no goroutine and no
// overhead.
func runWithContext(ctx context.Context, root *VM, fn func() (Object, error)) (Object, error) {
	if ctx == nil {
		return fn()
	}
	done := ctx.Done()
	if done == nil {
		return fn()
	}
	if err := ctx.Err(); err != nil {
		return Nil, err
	}

	var (
		ret      Object
		err      error
		finished = make(chan struct{})
	)
	go func() {
		defer close(finished)
		ret, err = fn()
	}()

	select {
	case <-done:
		root.Abort()
		<-finished
		if err == nil || errors.Is(err, ErrVMAborted) {
			err = ctx.Err()
		}
		return ret, err
	case <-finished:
		return ret, err
	}
}

func (inv *Invoker) invokeObject(co Object, args Args) (Object, error) {
	callee, _ := co.(CallerObject)
	if callee == nil {
		return Nil, ErrNotCallable.NewError(co.Type().Name())
	}
	return DoCall(callee, Call{
		VM:   inv.vm,
		Args: args,
	})
}

// Caller create new VM caller object.
func (inv *Invoker) Caller(args Args, namedArgs *NamedArgs) (VMCaller, error) {
	var validate = true

	if namedArgs == nil {
		namedArgs = NewNamedArgs()
	}

do:
	if inv.isCompiled {
		// a function of another program's constants: never run (Foreign)
		if err := inv.vm.Foreign(inv.callee.(*CompiledFunction)); err != nil {
			return nil, err
		}
		if inv.child == nil {
			inv.acquire(false)
		}

		if inv.child.Aborted() {
			return nil, ErrVMAborted
		}

		inv.child.StdIn = inv.vm.StdIn
		inv.child.StdOut = inv.vm.StdOut
		inv.child.StdErr = inv.vm.StdErr

		if validate && !inv.validArgs {
			if err := inv.callee.(*CompiledFunction).ValidateParamTypes(inv.vm, args); err != nil {
				return nil, err
			}
		}

		if err := inv.child.init(&RunOpts{Globals: inv.vm.globals, Args: args, NamedArgs: namedArgs, ReadFile: inv.vm.readFile}); err != nil {
			return nil, err
		}

		return &vmCompiledFuncCaller{
			callee:    inv.callee.(CallerObject),
			vm:        inv.child,
			args:      args,
			namedArgs: namedArgs,
			ctx:       inv.ctx,
		}, nil
	}

	callee, _ := inv.callee.(CallerObject)
	if callee == nil {
		return nil, ErrNotCallable.NewError(inv.callee.Type().Name())
	}

	if cwm, _ := callee.(MethodCaller); cwm != nil {
		callee, _ = cwm.CallerMethodWithValidationCheckOfArgs(args)
		if cf, _ := callee.(*CompiledFunction); cf != nil {
			inv.isCompiled = true
			inv.callee = cf
			validate = !inv.validArgs
			goto do
		}
	}

	caller := &vmObjectCaller{
		vm:        inv.vm,
		args:      args,
		callee:    callee,
		namedArgs: namedArgs,
	}
	return caller, nil
}
