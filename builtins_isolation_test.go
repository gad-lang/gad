package gad

import (
	"fmt"
	"sync"
	"testing"
)

// run compiles src with b's names and runs it with a copy of b (Build): its
// result as text.
func runWith(t *testing.T, b *Builtins, src string) string {
	t.Helper()
	res, err := Compile(NewSymbolTable(b.NameSet), []byte(src), CompileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ret, err := NewVM(b.Build(), res.Bytecode).Run()
	if err != nil {
		return "error: " + err.Error()
	}
	return ret.ToString()
}

// NewBuiltins takes no id of the process: made for each VM or render, it
// never wears out the 16 bits of a BuiltinType; the ids it gives are the
// same for the same Sets.
func TestNewBuiltinsTakesNoID(t *testing.T) {
	lastBuiltinMux.Lock()
	before := lastBuiltinType
	lastBuiltinMux.Unlock()
	for i := 0; i < 100000; i++ {
		NewBuiltins()
	}
	lastBuiltinMux.Lock()
	after := lastBuiltinType
	lastBuiltinMux.Unlock()
	if after != before {
		t.Fatalf("NewBuiltins took ids: %d → %d", before, after)
	}
	a := NewBuiltins().Set("x1", Int(1)).Set("x2", Int(2))
	b := NewBuiltins().Set("x1", Int(10)).Set("x2", Int(20))
	if a.NameSet["x2"] != b.NameSet["x2"] {
		t.Fatalf("the same Sets, other ids: %d, %d", a.NameSet["x2"], b.NameSet["x2"])
	}
	// a type registered after them: an id none of them gave
	if nt := NewBuiltinType(); nt <= a.NameSet["x2"] {
		t.Fatalf("NewBuiltinType %d not above a Builtins' %d", nt, a.NameSet["x2"])
	}
}

// Builtins made and Set at once (-race): the process's never written, each
// its own.
func TestBuiltinsSetAtOnce(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("only%d", i)
			b := NewBuiltins().Set(name, Int(i))
			if got := b.Objects[b.NameSet[name]]; got != Int(i) {
				t.Errorf("%s: %v", name, got)
			}
			NewBuiltinType()
		}(i)
	}
	wg.Wait()
	for i := 0; i < 32; i++ {
		if _, ok := BuiltinsMap[fmt.Sprintf("only%d", i)]; ok {
			t.Fatalf("Set wrote the process's builtins")
		}
	}
}

// A method a program adds to a builtin (met ~str, met str of another
// type, met ~len) stays in its copy (Build): another copy's — at once too
// (-race) — as it was; the original's targets never rewritten.
func TestMethodsStayInBuild(t *testing.T) {
	scripts := []string{
		`met ~str(x int) => "HACK"; return str(1)`,
		`met str(x []int) => "HACK"; return str([1])`,
		`met ~len(x str) => 777; return len("ab")`,
	}
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			b := NewBuiltins()
			if i%2 == 0 {
				runWith(t, b, scripts[(i/2)%len(scripts)])
				return
			}
			if got := runWith(t, b, `return str(1) + " " + str(len("ab")) + " " + str([1])`); got != "1 2 [1]" {
				t.Errorf("another copy's builtins changed: %q", got)
			}
		}(i)
	}
	wg.Wait()
	if got := runWith(t, NewBuiltins(), `return str(1) + " " + str(len("ab"))`); got != "1 2" {
		t.Fatalf("after: %q", got)
	}
}

// The copy of a tree of methods is deep: its nodes' parents the copy's,
// NextVar its own, a method of it its own.
func TestMethodArgTypeCopy(t *testing.T) {
	f := NewFunc("f", nil)
	add := func(types ParamsTypes, v Int) {
		h := NewFunction("h", func(Call) (Object, error) { return v, nil })
		if err := f.Methods.Add(types, NewCallerMethod(f, h), false, nil); err != nil {
			t.Fatal(err)
		}
	}
	add(ParamsTypes{ObjectTypes{TInt}, ObjectTypes{TStr}}, 1)
	add(ParamsTypes{ObjectTypes{TStr}}, 2)
	cp := f.Methods.Copy()
	var walk func(m Methods, parent *MethodArgType)
	walk = func(m Methods, parent *MethodArgType) {
		for _, at := range m {
			if at.parent != parent {
				t.Fatalf("a node of the copy's parent is the original's")
			}
			walk(at.Next, at)
			walk(at.NextVar, at)
		}
	}
	walk(cp.Next, cp)
	n := 0
	cp.Walk(func(m *TypedCallerMethod) any {
		n++
		f.Methods.Walk(func(o *TypedCallerMethod) any {
			if o == m || o.CallerMethod == m.CallerMethod {
				t.Fatalf("a method of the copy is the original's")
			}
			return nil
		})
		return nil
	})
	if n == 0 {
		t.Fatal("no method in the copy")
	}
}
