package gad_test

import (
	"testing"
	"time"

	. "github.com/gad-lang/gad"
)

// The quota of allocation of a run (gad-lang/gad#33): what grows is
// charged — texts, arrays, dicts, the builtins of a size before they
// allocate, the iterations made in Go —, the run aborted when it is spent
// (ErrAllocLimit, not caught by try/catch), in its whole tree; within it, or
// with none, the run is as before.
func TestVMAllocLimit(t *testing.T) {
	run := func(src string, max int64, args ...Object) (Object, error) {
		t.Helper()
		bi := NewBuiltins()
		res, err := Compile(NewSymbolTable(bi.NameSet), []byte(src), DefaultCompileOptions)
		if err != nil {
			t.Fatal(err)
		}
		vm := NewVM(bi.Build(), res.BC())
		done := make(chan struct{})
		var (
			ret  Object
			rerr error
		)
		go func() {
			defer close(done)
			ret, rerr = vm.RunOpts(&RunOpts{MaxAlloc: max, Args: Args{args}})
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			vm.Kill()
			t.Fatalf("%s: not stopped", src)
		}
		return ret, rerr
	}
	const quota = 1 << 20 // 1 MiB
	for _, c := range []struct{ name, src string }{
		{"a text grown", `s := ""; for { s += "xxxxxxxxxxxxxxxx" }`},
		{"a text doubled", `s := "x"; for { s = s + s }`},
		{"an array appended", `a := []; for { a += 1 }`},
		{"a comprehension", `return [i for i in 0..100000000]`},
		{"a dict grown", `d := {}; i := 0; for { d[str(i)] = i; i++ }`},
		{"repeat", `return repeat("x", 1000000000000)`},
		{"repeat of an array", `return repeat([1, 2], 1000000000000)`},
		{"strings.repeat", `return strings.repeat("ab", 1000000000000)`},
		{"padLeft", `return strings.padLeft("x", 1000000000000)`},
		{"collect", `return collect(0..1000000000)`},
		{"toArray", `return toArray(0..1000000000)`},
		{"caught", `try { s := ""; for { s += "xxxxxxxxxxxxxxxx" } } catch e { return "caught" }`},
		{"in a function", `f := func() { a := []; for { a += 1 } }; f()`},
		{"a dict grown in place", `d := {}; i := 0; for { d += {[str(i)]: i}; i++ }`},
		{"an array copied", `a := [1, 2, 3, 4, 5, 6, 7, 8]; for { b := a + a }`},
		{"a size beyond counting", `return repeat([1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17], 9223372036854775807)`},
		{"in a callback of a builtin", `return collect(map(0..100000000, func(i) { return [i, i] }))`},
	} {
		start := time.Now()
		ret, err := run(c.src, quota)
		if err != ErrAllocLimit {
			t.Errorf("%s: %v %v, want ErrAllocLimit", c.name, ret, err)
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("%s: took %v", c.name, d)
		}
	}

	// within the quota, or with none: as before
	src := `a := [i * 2 for i in 0..100]; s := ""; for v in a { s += str(v) }; return len(s)`
	want, err := run(src, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, max := range []int64{quota, 0} {
		if ret, err := run(src, max); err != nil || ret != want {
			t.Errorf("quota %d: %v %v, want %v", max, ret, err, want)
		}
	}

	// a Go function charges by VM.Charge: its run aborted
	big := NewFunction("big", func(c Call) (Object, error) {
		if !c.VM.Charge(2 * quota) {
			return nil, ErrAllocLimit
		}
		return Str("never"), nil
	})
	if ret, err := run(`param big; return big()`, quota, big); err != ErrAllocLimit {
		t.Errorf("a Go function: %v %v", ret, err)
	}
	// no quota: Charge always true
	if ret, err := run(`param big; return big()`, 0, big); err != nil || ret != Str("never") {
		t.Errorf("no quota: %v %v", ret, err)
	}
}

// A run starts its quota again: a VM run again after its quota was spent
// runs as before.
func TestVMAllocLimitRunAgain(t *testing.T) {
	bi := NewBuiltins()
	res, err := Compile(NewSymbolTable(bi.NameSet), []byte(`param n; s := ""; for i in 0..n { s += "xxxxxxxx" }; return len(s)`),
		DefaultCompileOptions)
	if err != nil {
		t.Fatal(err)
	}
	vm := NewVM(bi.Build(), res.BC())
	if _, err := vm.RunOpts(&RunOpts{MaxAlloc: 1 << 10, Args: Args{{Int(100000)}}}); err != ErrAllocLimit {
		t.Fatalf("spent: %v", err)
	}
	if ret, err := vm.RunOpts(&RunOpts{MaxAlloc: 1 << 10, Args: Args{{Int(10)}}}); err != nil || ret != Int(88) {
		t.Fatalf("again: %v %v", ret, err)
	}
}

// Allocated is what the run charged: within its quota, after it; none
// without a quota.
func TestVMAllocated(t *testing.T) {
	bi := NewBuiltins()
	res, err := Compile(NewSymbolTable(bi.NameSet), []byte(`s := ""; for i in 0..9 { s += "xxxxxxxx" }; return len(s)`), DefaultCompileOptions)
	if err != nil {
		t.Fatal(err)
	}
	vm := NewVM(bi.Build(), res.BC())
	if _, err := vm.RunOpts(&RunOpts{MaxAlloc: 1 << 20}); err != nil {
		t.Fatal(err)
	}
	// the texts made: 8, 16, … 80 bytes
	if n := vm.Allocated(); n < 440 || n > 1<<20 {
		t.Errorf("allocated %d", n)
	}
	if _, err := vm.RunOpts(&RunOpts{}); err != nil || vm.Allocated() != 0 {
		t.Errorf("no quota: %d %v", vm.Allocated(), err)
	}
}
