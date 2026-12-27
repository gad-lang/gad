package gad

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"
)

// Session compiles and runs programs one after another sharing their state:
// one VM — its builtins, and the methods a program adds to them —, the
// variables a program declares (its locals, kept between runs: the next
// program reads them by name), the Globals, and one pool of constants — so a
// program calls the functions of those compiled before it in the session.
// Compile and Run are apart: the programs may be compiled first and run
// after, in their order. A program of another session, or compiled outside
// one, is never run by it (ErrForeignFunction). A Run returns the value of
// the program's return, else its last expression's (as Eval).
//
// A Session runs one program at a time (Compile and Run lock it); two
// sessions are apart: neither sees the other's variables nor its methods.
type Session struct {
	mu           sync.Mutex
	st           *SymbolTable
	opts         CompileOptions
	runOpts      *RunOpts
	vm           *VM
	locals       []Object
	modulesCache []*Module
	pool         uint64
}

// NewSession is a session of the builtins (nil: gad's; a host's, with its
// reserved builtins given: StaticBuiltins.With), compiled with opts (its
// Constants and ConstantsPool the session's) and run with runOpts (nil: no
// arguments; its Globals nil: a Dict of its own).
func NewSession(builtins *StaticBuiltins, opts CompileOptions, runOpts *RunOpts) *Session {
	if builtins == nil {
		builtins = NewBuiltins().Build()
	}
	if runOpts == nil {
		runOpts = &RunOpts{}
	}
	if runOpts.Globals == nil {
		runOpts.Globals = Dict{}
	}
	if opts.moduleStore == nil {
		opts.moduleStore = newModuleStore()
	}
	if opts.embeddedStore == nil {
		opts.embeddedStore = newEmbeddedStore()
	}
	pool := NewConstantsPool()
	opts.Constants, opts.ConstantsPool = nil, pool
	return &Session{
		st:      NewSymbolTable(builtins.builtins.NameSet),
		opts:    opts,
		runOpts: runOpts,
		vm:      NewVM(builtins, nil).SetRecover(true),
		pool:    pool,
	}
}

// Compile compiles src after the programs compiled before in the session:
// their variables and functions its, its constants after theirs.
func (s *Session) Compile(src []byte) (*Bytecode, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// a compile that fails leaves the session as it was (its variables, its
	// modules)
	snap := s.snapshot()
	res, err := Compile(s.st, src, s.opts)
	if err != nil {
		s.restore(snap)
		return nil, err
	}
	bc := res.Bytecode
	// the next program's constants after these
	s.opts.Constants = bc.Constants
	// its last expression its value, when it returns none
	(*Eval).fixOpPop(nil, bc)
	return bc, nil
}

// Run runs bc, a program compiled by the session (Compile), on its VM: the
// variables the programs before it set, their methods on the builtins, the
// Globals. ctx done aborts it. A program not of the session: an error.
func (s *Session) Run(ctx context.Context, bc *Bytecode) (ret Object, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if bc == nil || bc.Pool != s.pool {
		return nil, ErrForeignFunction.NewError("the program is not of this Session (compile it by Session.Compile)")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	vm := s.vm
	vm.SetBytecode(bc)
	vm.modulesCache = s.modulesCache
	select {
	case <-ctx.Done():
		err = ctx.Err()
	default:
		done := make(chan struct{})
		go func() {
			defer close(done)
			copy(vm.stack[:], s.locals)
			ret, err = vm.RunOpts(s.runOpts)
		}()
		select {
		case <-ctx.Done():
			// aborted until it ends: an abort before the run started is
			// cleared by it (a run clears an abort) — aborted again
			tick := time.NewTicker(5 * time.Millisecond)
			vm.Abort()
		wait:
			for {
				select {
				case <-done:
					break wait
				case <-tick.C:
					vm.Abort()
				}
			}
			tick.Stop()
			if err == nil {
				err = ctx.Err()
			}
		case <-done:
		}
	}
	s.modulesCache = vm.modulesCache
	s.locals = vm.GetLocals(s.locals)
	vm.Clear()
	return
}

// Exec compiles src (Compile) and runs it (Run).
func (s *Session) Exec(ctx context.Context, src []byte) (Object, error) {
	bc, err := s.Compile(src)
	if err != nil {
		return nil, err
	}
	return s.Run(ctx, bc)
}

// Globals are the session's globals (RunOpts.Globals).
func (s *Session) Globals() Object { return s.runOpts.Globals }

// Builtins are the builtins of the session's VM — its own table once a
// program changed one (a method added: VM.OwnObject).
func (s *Session) Builtins() *StaticBuiltins {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.vm.Builtins
}

// sessionSnapshot is what a compile changes of a session: its root symbol
// table's definitions, its modules and embeddeds (restore: as they were).
type sessionSnapshot struct {
	maxDefinition, numDefinition int
	store                        map[string]*Symbol
	frees                        []*Symbol
	shadowed                     []string
	localNames                   map[int]string
	disabled                     map[string]struct{}
	modulesCount                 int
	modulesStore                 map[string]*storeItem
	modulesItems                 []*storeItem
	embedded                     map[string]int
}

func (s *Session) snapshot() sessionSnapshot {
	st, ms := s.st, s.opts.moduleStore
	return sessionSnapshot{
		maxDefinition: st.maxDefinition, numDefinition: st.numDefinition,
		store: maps.Clone(st.store), frees: slices.Clone(st.frees), shadowed: slices.Clone(st.shadowedBuiltins),
		localNames: maps.Clone(st.localNames), disabled: maps.Clone(st.disabledBuiltins),
		modulesCount: ms.count, modulesStore: maps.Clone(ms.store), modulesItems: slices.Clone(ms.items),
		embedded: maps.Clone(s.opts.embeddedStore),
	}
}

func (s *Session) restore(p sessionSnapshot) {
	st, ms := s.st, s.opts.moduleStore
	st.maxDefinition, st.numDefinition = p.maxDefinition, p.numDefinition
	st.store, st.frees, st.shadowedBuiltins = p.store, p.frees, p.shadowed
	st.localNames, st.disabledBuiltins = p.localNames, p.disabled
	ms.count, ms.store, ms.items = p.modulesCount, p.modulesStore, p.modulesItems
	s.opts.embeddedStore = p.embedded
}
