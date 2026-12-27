// Copyright (c) 2020-2023 Ozan Hacıbekiroğlu.
// Use of this source code is governed by a MIT License
// that can be found in the LICENSE file.

package gad

import (
	"context"
)

// Eval compiles and runs scripts within same scope.
// If executed script's return statement has no value to return or return is
// omitted, it returns last value on stack.
// Warning: Eval is not safe to use concurrently.
type Eval struct {
	st     *SymbolTable
	Locals []Object
	*RunOpts
	Opts         CompileOptions
	VM           *VM
	ModulesCache []*Module
}

// NewEval returns new Eval object.
func NewEval(builtins *StaticBuiltins, st *SymbolTable, opts CompileOptions, runOpts ...*RunOpts) *Eval {
	if builtins == nil {
		b := NewBuiltins()
		builtins = b.Build()
		if st == nil {
			st = NewSymbolTable(builtins.builtins.NameSet)
		} else {
			st.builtins = builtins.builtins.NameSet
		}
	}

	var runopts *RunOpts
	for _, runopts = range runOpts {
	}
	if runopts == nil {
		runopts = &RunOpts{}
	}
	if runopts.Globals == nil {
		runopts.Globals = Dict{}
	}
	if opts.moduleStore == nil {
		opts.moduleStore = newModuleStore()
	}
	if opts.embeddedStore == nil {
		opts.embeddedStore = newEmbeddedStore()
	}

	return &Eval{
		st:      st,
		RunOpts: runopts,
		Opts:    opts,
		VM:      NewVM(builtins, nil).SetRecover(true),
	}
}

// RunScript compiles, runs given script and returns last value on stack.
func (r *Eval) RunScript(ctx context.Context, script []byte) (ret Object, bytecode *Bytecode, err error) {
	res, err := Compile(r.st, script, r.Opts)
	if err != nil {
		return nil, nil, err
	}
	bytecode = res.Bytecode
	ret, err = r.Run(ctx, bytecode)
	return
}

func (r *Eval) SymbolTable() *SymbolTable {
	return r.st
}

// Run Bytecode and returns last value on stack.
func (r *Eval) Run(ctx context.Context, bytecode *Bytecode) (ret Object, err error) {
	r.Opts.Constants = bytecode.Constants
	// the next scripts continue its pool of constants
	r.Opts.ConstantsPool = bytecode.Pool
	r.fixOpPop(bytecode)
	r.VM.SetBytecode(bytecode)

	if ctx == nil {
		ctx = context.Background()
	}

	r.VM.modulesCache = r.ModulesCache
	ret, err = r.run(ctx)
	r.ModulesCache = r.VM.modulesCache
	r.Locals = r.VM.GetLocals(r.Locals)
	r.VM.Clear()
	return
}

func (r *Eval) run(ctx context.Context) (ret Object, err error) {
	doneCh := make(chan struct{})
	// Always check whether context is done before running VM because
	// parser and compiler may take longer than expected or context may be
	// canceled for any reason before run, so use two selects.
	select {
	case <-ctx.Done():
		r.VM.Abort()
		err = ctx.Err()
	default:
		go func() {
			defer close(doneCh)
			copy(r.VM.stack[:], r.Locals)
			ret, err = r.VM.RunOpts(r.RunOpts)
		}()

		select {
		case <-ctx.Done():
			r.VM.Abort()
			<-doneCh
			if err == nil {
				err = ctx.Err()
			}
		case <-doneCh:
		}
	}
	return
}

// fixOpPop changes OpPop and OpReturn Opcodes to force VM to return last value on top of stack.
func (*Eval) fixOpPop(bytecode *Bytecode) {
	var (
		prevOp, lastOp Opcode
		fixPos         int
	)

	IterateInstructions(bytecode.Main.Instructions,
		func(pos int, opcode Opcode, operands []int, offset int) bool {
			if prevOp == 0 {
				prevOp = opcode
			} else {
				prevOp = lastOp
			}
			fixPos = -1
			lastOp = opcode
			if prevOp == OpPop && lastOp == OpReturn && operands[0] == 0 {
				fixPos = pos - 1
			}
			return true
		},
	)

	if fixPos > 0 {
		bytecode.Main.Instructions[fixPos] = byte(OpNoOp) // overwrite OpPop
		bytecode.Main.Instructions[fixPos+2] = 1          // set number of return to 1
	}
}
