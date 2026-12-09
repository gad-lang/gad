package gad_test

import (
	"testing"
	"time"

	. "github.com/gad-lang/gad"
)

// Kill aborts a VM for good: a run going on, a run started after (an Abort a
// run clears before it, a Kill it does not), a function of it called from
// Go after — its tree's VMs too.
func TestVMKill(t *testing.T) {
	compile := func(src string) *VM {
		t.Helper()
		bi := NewBuiltins()
		res, err := Compile(NewSymbolTable(bi.NameSet), []byte(src), DefaultCompileOptions)
		if err != nil {
			t.Fatal(err)
		}
		return NewVM(bi.Build(), res.BC())
	}
	// a run going on
	vm := compile(`for {}`)
	time.AfterFunc(50*time.Millisecond, vm.Kill)
	done := make(chan error, 1)
	go func() { _, err := vm.Run(); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a run going on: not aborted")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a run going on: not aborted")
	}
	// a run after: aborted, where an Abort before it is cleared
	vm = compile(`return 1`)
	vm.Abort()
	if ret, err := vm.Run(); err != nil || ret != Int(1) {
		t.Fatalf("after an Abort: %v %v", ret, err)
	}
	vm.Kill()
	if _, err := vm.Run(); err == nil {
		t.Error("a run after a Kill")
	}
	// a function of it called from Go after: a class's default computed
	vm = compile(`forever := func() { for {} }
		class C { n int = forever() }
		return C`)
	ret, err := vm.Run()
	if err != nil {
		t.Fatal(err)
	}
	vm.Kill()
	go func() { _, err := ret.(*Class).Call(Call{VM: vm}); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a function called after a Kill ran")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a function called after a Kill: not aborted")
	}
	// a VM of its tree killed: the root running now aborted too, and killed
	bi := NewBuiltins()
	res, err := Compile(NewSymbolTable(bi.NameSet), []byte(`for {}`), DefaultCompileOptions)
	if err != nil {
		t.Fatal(err)
	}
	vm = NewVM(bi.Build(), res.BC())
	go func() { _, err := vm.Run(); done <- err }()
	time.Sleep(50 * time.Millisecond)
	vm.Fork(res.BC().Main, false).Kill()
	select {
	case err := <-done:
		if err == nil {
			t.Error("the root of a VM killed ran on")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the root of a VM killed: not aborted")
	}
	if !vm.Killed() {
		t.Error("the root of a VM killed: not killed")
	}
}
