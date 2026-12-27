package gad

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

func sessionOf(t *testing.T, ctxValue Object) (*Session, *Builtins) {
	t.Helper()
	b := NewBuiltins()
	b.Reserve("ctx")
	static, err := b.Build().WithNames(map[string]Object{"ctx": ctxValue})
	if err != nil {
		t.Fatal(err)
	}
	return NewSession(static, CompileOptions{}, nil), b
}

// Programs one after another in a session: the first's variable read by the
// second, which declares another, a function and a method of a builtin —
// all read by the third —, and the reserved builtin of the context.
func TestSessionSharesState(t *testing.T) {
	s, _ := sessionOf(t, Str("C"))
	ctx := context.Background()
	for i, c := range []struct{ src, want string }{
		{`a := 1`, "nil"},
		{`b := a + 1; f := func(x) { return "f" + x }; met ~str(x []int) => "S"; b`, "2"},
		{`str(a) + str(b) + str([1]) + f("!") + ctx`, "12Sf!C"},
	} {
		ret, err := s.Exec(ctx, []byte(c.src))
		if err != nil || ret.ToString() != c.want {
			t.Fatalf("%d: %v %v, want %s", i+1, ret, err, c.want)
		}
	}
}

// Compile and Run apart: the programs compiled first, run after in their
// order; one of another session, or compiled outside one, refused.
func TestSessionCompileThenRun(t *testing.T) {
	s, b := sessionOf(t, Int(0))
	var bcs []*Bytecode
	for _, src := range []string{`a := 10`, `g := func() { return a * 2 }`, `g() + 1`} {
		bc, err := s.Compile([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		bcs = append(bcs, bc)
	}
	var ret Object
	var err error
	for _, bc := range bcs {
		if ret, err = s.Run(context.Background(), bc); err != nil {
			t.Fatal(err)
		}
	}
	if ret != Int(21) {
		t.Fatalf("ran after: %v", ret)
	}
	other, _ := sessionOf(t, Int(0))
	if _, err := other.Run(context.Background(), bcs[0]); err == nil || !strings.Contains(err.Error(), "ForeignFunction") {
		t.Fatalf("another session's program: %v", err)
	}
	res, err := Compile(NewSymbolTable(b.NameSet), []byte(`1`), CompileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Run(context.Background(), res.Bytecode); err == nil {
		t.Fatal("a program compiled outside the session ran")
	}
}

// A function of a program called by another of another pool — outside a
// session, two compiles sharing globals — is an error, never a panic nor
// the constants of the wrong program read; by the Invoker too (a function
// called by a builtin).
func TestForeignFunctionIsAnError(t *testing.T) {
	b := NewBuiltins()
	compile := func(src string) *Bytecode {
		res, err := Compile(NewSymbolTable(b.NameSet), []byte(src), CompileOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return res.Bytecode
	}
	g := Dict{}
	static := b.Build()
	if _, err := NewVM(static, compile(`global f; global t; f = func(x) { return "x" + x + "y" }; t = func(x [2]int) => x`)).RunOpts(&RunOpts{Globals: g}); err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{
		`global f; return f("-")`,
		`global f; return toArray(map([1], f))`,
		// the other program's constants longer than f's: never read wrong
		`global f; x := ["a", "b", "c", "d", "e", "f"]; return f("-")`,
		// a typed function's params validated by the Invoker: the gate first
		`global t; return toArray(map([1], t))`,
	} {
		ret, err := NewVM(static, compile(src)).RunOpts(&RunOpts{Globals: g})
		if err == nil || !strings.Contains(err.Error(), "ForeignFunctionError") {
			t.Errorf("%s: %v %v", src, ret, err)
		}
	}
}

// Two sessions of the same builtins, at once (-race): neither sees the
// other's variables nor its methods.
func TestSessionsApart(t *testing.T) {
	b := NewBuiltins()
	static := b.Build()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := NewSession(static, CompileOptions{}, nil)
			ctx := context.Background()
			if i%2 == 0 {
				if _, err := s.Exec(ctx, []byte(`mine := 1; met ~str(x []int) => "S"`)); err != nil {
					t.Error(err)
				}
				if ret, err := s.Exec(ctx, []byte(`str([1]) + str(mine)`)); err != nil || ret.ToString() != "S1" {
					t.Errorf("its own: %v %v", ret, err)
				}
				return
			}
			if ret, err := s.Exec(ctx, []byte(`str([1])`)); err != nil || ret.ToString() != "[1]" {
				t.Errorf("another session's method: %v %v", ret, err)
			}
			if _, err := s.Compile([]byte(`mine`)); err == nil {
				t.Error("another session's variable")
			}
		}(i)
	}
	wg.Wait()
}

// A run whose context is done is aborted; the session runs the next.
func TestSessionContext(t *testing.T) {
	s := NewSession(nil, CompileOptions{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := s.Exec(ctx, []byte(`for { }`)); err == nil {
		t.Fatal("a loop forever ran")
	}
	if ret, err := s.Exec(context.Background(), []byte(`1 + 1`)); err != nil || ret != Int(2) {
		t.Fatalf("after: %v %v", ret, err)
	}
}

// A compile that fails leaves the session as it was: a variable it declared
// never seen by the next program; the next compiles and runs.
func TestSessionFailedCompile(t *testing.T) {
	s := NewSession(nil, CompileOptions{}, nil)
	ctx := context.Background()
	if _, err := s.Exec(ctx, []byte(`a := 1`)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Compile([]byte(`ghost := 2; nope()`)); err == nil {
		t.Fatal("a broken program compiled")
	}
	if _, err := s.Compile([]byte(`ghost`)); err == nil {
		t.Fatal("a variable of a failed compile seen")
	}
	if ret, err := s.Exec(ctx, []byte(`b := a + 1; b`)); err != nil || ret != Int(2) {
		t.Fatalf("after: %v %v", ret, err)
	}
}

// A context done before the run starts still stops it (aborted until it
// ends).
func TestSessionContextBeforeStart(t *testing.T) {
	s := NewSession(nil, CompileOptions{}, nil)
	bc, err := s.Compile([]byte(`for { }`))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(i)*time.Microsecond)
		start := time.Now()
		if _, err := s.Run(ctx, bc); err == nil {
			t.Fatal("a loop forever ran")
		}
		cancel()
		if time.Since(start) > time.Second {
			t.Fatalf("took %v", time.Since(start))
		}
	}
}

// A failed compile that declared params leaves them as they were: the next
// program runs.
func TestSessionFailedCompileParams(t *testing.T) {
	s := NewSession(nil, CompileOptions{}, nil)
	if _, err := s.Compile([]byte(`param *rest; nope()`)); err == nil {
		t.Fatal("a broken program compiled")
	}
	if ret, err := s.Exec(context.Background(), []byte(`1`)); err != nil || ret != Int(1) {
		t.Fatalf("after: %v %v", ret, err)
	}
}
