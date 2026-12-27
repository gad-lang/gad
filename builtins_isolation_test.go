package gad

import (
	"fmt"
	"strings"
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

// A builtin reserved (Reserve) takes the object each VM is given (With): one
// program compiled once, run with each its own context — at once too
// (-race) —, the VMs it forks (a function called by filter) with it too; not
// given, an error telling so; an id not reserved never replaced.
func TestReservedBuiltins(t *testing.T) {
	b := NewBuiltins()
	ctx := b.Reserve("ctx")
	res, err := Compile(NewSymbolTable(b.NameSet),
		[]byte(`return str(ctx.n) + " " + str(len(toArray(filter([1, 2, 3], func(x) { return x > ctx.n }))))`), CompileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	static := b.Build()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			n := Int(i % 3)
			s, err := static.With(map[BuiltinType]Object{ctx: Dict{"n": n}})
			if err != nil {
				t.Error(err)
				return
			}
			ret, err := NewVM(s, res.Bytecode).Run()
			if err != nil {
				t.Error(err)
				return
			}
			if want := fmt.Sprintf("%d %d", n, 3-n); ret.ToString() != want {
				t.Errorf("context %d: %q, want %q", n, ret.ToString(), want)
			}
		}(i)
	}
	wg.Wait()
	// not given: an error telling so
	if _, err := NewVM(static, res.Bytecode).Run(); err == nil || !strings.Contains(err.Error(), "not given") {
		t.Fatalf("not given: %v", err)
	}
	// a native one, or one not reserved: never replaced
	if _, err := static.With(map[BuiltinType]Object{b.NameSet["str"]: Int(1)}); err == nil {
		t.Fatal("a native builtin replaced")
	}
	b2 := NewBuiltins().Set("plain", Int(1))
	if _, err := b2.Build().WithNames(map[string]Object{"plain": Int(2)}); err == nil {
		t.Fatal("a builtin not reserved replaced")
	}
	// by name
	s, err := static.WithNames(map[string]Object{"ctx": Dict{"n": Int(2)}})
	if err != nil {
		t.Fatal(err)
	}
	if ret, err := NewVM(s, res.Bytecode).Run(); err != nil || ret.ToString() != "2 1" {
		t.Fatalf("by name: %v %v", ret, err)
	}
}

// A function given as a context's builtin is called as any (and takes the
// methods a program adds to it in its VM only).
func TestReservedFunction(t *testing.T) {
	b := NewBuiltins()
	b.Reserve("twice")
	res, err := Compile(NewSymbolTable(b.NameSet), []byte(`return twice(21)`), CompileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s, err := b.Build().WithNames(map[string]Object{"twice": NewFunction("twice", func(c Call) (Object, error) {
		return c.Args.Get(0).(Int) * 2, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	if ret, err := NewVM(s, res.Bytecode).Run(); err != nil || ret != Int(42) {
		t.Fatalf("twice: %v %v", ret, err)
	}
}

// Contexts made of one StaticBuiltins (With) at once (-race): a method a
// context's program adds — to a native, to its own function — never
// another's; a reserved builtin not given has its type (no panic).
func TestContextsIsolated(t *testing.T) {
	b := NewBuiltins()
	b.Reserve("f")
	static := b.Build()
	compile := func(src string) *Bytecode {
		res, err := Compile(NewSymbolTable(b.NameSet), []byte(src), CompileOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return res.Bytecode
	}
	hack := compile(`met str(x []int) => "HACK"; met ~len(x str) => 7; return str([1]) + str(len("ab")) + str(f(1))`)
	clean := compile(`return str([1]) + " " + str(len("ab")) + " " + str(f(1))`)
	shared := NewFunction("f", func(c Call) (Object, error) { return c.Args.Get(0), nil })
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s, err := static.WithNames(map[string]Object{"f": shared})
			if err != nil {
				t.Error(err)
				return
			}
			if i%2 == 0 {
				if ret, err := NewVM(s, hack).Run(); err != nil || ret.ToString() != "HACK71" {
					t.Errorf("hack: %v %v", ret, err)
				}
				return
			}
			if ret, err := NewVM(s, clean).Run(); err != nil || ret.ToString() != "[1] 2 1" {
				t.Errorf("a context changed another's: %v %v", ret, err)
			}
		}(i)
	}
	wg.Wait()
	ret, err := NewVM(static, compile(`return typeName(f)`)).Run()
	if err != nil || ret.ToString() != "reservedBuiltin" {
		t.Fatalf("type of a reserved builtin: %v %v", ret, err)
	}
}

// A module's type (time.Time) is each VM's copy: a method a program adds to
// it — read by its name, or through its module — never another VM's, at once
// too (-race); the copy is the type still — told by its id: typeof ==,
// ===, a param of it, :: it.
func TestModuleTypesCopied(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			switch i % 3 {
			case 0:
				if got := runWith(t, NewBuiltins(), `met ~time.Time(x int) => "X"; return time.Time(1)`); got != "X" {
					t.Errorf("met by its name: %q", got)
				}
			case 1:
				runWith(t, NewBuiltins(), `m := time; met ~m.Time(x int) => "Y"; return 1`)
			default:
				if got := runWith(t, NewBuiltins(), `return typeName(time.Time(1))`); got == "X" || got == "Y" || strings.HasPrefix(got, "error") {
					t.Errorf("another VM's method: %q", got)
				}
			}
		}(i)
	}
	wg.Wait()
	got := runWith(t, NewBuiltins(), `
v := time.Time(0)
f := func(x time.Time) => true
m := time
return [typeof(v) == time.Time, typeof(v) === time.Time, f(v), (v :: time.Time) == v, m.Time == time.Time, typeof(v) == m.Time]`)
	if got != "[true, true, true, true, true, true]" {
		t.Fatalf("the type copied: %s", got)
	}
}

// A builtin type reached by an instance (typeof(time.now())) is the VM's
// copy: a method added to it never another VM's; a namespace of a dict
// (gad) each VM's own — at once too (-race).
func TestTypeOfAndDictNamespaces(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			switch i % 3 {
			case 0:
				runWith(t, NewBuiltins(), `T := typeof(time.Time(0)); met ~T(x int) => "X"; addMethod(typeof(time.Time(0)), func(x str) => "Y"; override=true); return 1`)
			case 1:
				runWith(t, NewBuiltins(), `m := gad; m.mine = 1; return 1`)
			default:
				if got := runWith(t, NewBuiltins(), `m := gad; return str(time.Time(1) == "X") + " " + str(m.mine == nil)`); got != "false true" {
					t.Errorf("another VM's: %q", got)
				}
			}
		}(i)
	}
	wg.Wait()
	if got := runWith(t, NewBuiltins(), `return typeof(time.Time(0)) === time.Time`); got != "true" {
		t.Fatalf("typeof: %s", got)
	}
}

// A type of the process with no builtin id of its own (gad.Class, a *Type of
// the namespace gad; iterator's): a VM's program adding a method to it gets
// the VM's copy of it, made then (OwnType) — the method its VM's: gad.Class
// read again is the copy —; another VM's as it was, at once too (-race).
func TestProcessTypesCopiedOnDemand(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				if got := runWith(t, NewBuiltins(), `C := gad.Class; addMethod(C, func(x int) => "C"); return gad.Class(1)`); got != "C" {
					t.Errorf("the VM's copy: %q", got)
				}
				return
			}
			if got := runWith(t, NewBuiltins(), `return gad.Class(1)`); got == "C" {
				t.Errorf("another VM's method: %q", got)
			}
		}(i)
	}
	wg.Wait()
	orig := BuiltinObjects[BuiltinStr]
	if !IsProcessObject(orig) || IsProcessObject(NewBuiltins().Build().Get(BuiltinStr)) {
		t.Fatalf("IsProcessObject: a process's object (%T), a VM's copy", orig)
	}
	s := NewBuiltins().Build()
	vm := NewVM(s, nil)
	it := s.Get(BuiltinIterator).(*Type)
	own, _ := vm.OwnType(it)
	again, _ := vm.OwnType(it)
	if own == it || !own.Equal(it) || !it.Equal(own) || vm.Builtins.Get(BuiltinIterator) != Object(own) || again != own {
		t.Fatal("OwnType: a copy of its own, the type still, in the VM's builtin slot, once")
	}
	if s.Get(BuiltinIterator) != Object(it) || vm.Builtins == s {
		t.Fatal("OwnType changed the shared StaticBuiltins")
	}
}

// VMs that share one StaticBuiltins, at once (-race): those that change a
// type of it (a method, a static) take a table of their own (the shared one
// never changed); a type a host shares not in any registry (in Globals) is
// taken as shared too — a VM writing it writes its copy.
func TestSharedStaticNeverChanged(t *testing.T) {
	b := NewBuiltins()
	static := b.Build()
	free := NewType("free")
	run := func(src string) string {
		st := NewSymbolTable(b.NameSet)
		st.DefineGlobal("T")
		res, err := Compile(st, []byte(src), CompileOptions{})
		if err != nil {
			t.Fatal(err)
		}
		ret, err := NewVM(static, res.Bytecode).RunOpts(&RunOpts{Globals: Dict{"T": free}})
		if err != nil {
			return "error: " + err.Error()
		}
		return ret.ToString()
	}
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			switch i % 3 {
			case 0:
				if got := run(`global T; addMethod(gad.Class, func(x int) => "C"); C := gad.Class; C.mine = 1; D := gad.Class; return str(gad.Class(1)) + str(D.mine)`); got != "C1" {
					t.Errorf("its own: %q", got)
				}
			case 1:
				// a type the host shares (not of the VM's builtins): refused
				if got := run(`global T; T.mine = 2; return 1`); !strings.HasPrefix(got, "error") {
					t.Errorf("a host's type written: %q", got)
				}
			default:
				if got := run(`global T; C := gad.Class; return str(C.mine == nil) + " " + str(T.mine == nil)`); got != "true true" {
					t.Errorf("another VM's: %q", got)
				}
			}
		}(i)
	}
	wg.Wait()
	if free.Static != nil && free.Static["mine"] != nil {
		t.Fatal("a type the host shares written")
	}
	if c := static.Get(static.builtins.NameSet["gad"]).(Dict)["Class"]; c.(*Type).origin != nil {
		t.Fatal("the shared table's gad.Class replaced")
	}
}

// VMs sharing one StaticBuiltins, at once (-race): one adding methods to
// natives (str, len) and to a module's type (time.Time) makes the table its
// own first — the shared one never changed —, the others' as they were.
func TestSharedNativesNeverChanged(t *testing.T) {
	b := NewBuiltins()
	static := b.Build()
	strBefore := static.Get(BuiltinStr)
	compile := func(src string) *Bytecode {
		res, err := Compile(NewSymbolTable(b.NameSet), []byte(src), CompileOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return res.Bytecode
	}
	hack := compile(`met ~str(x int) => "HACK"; met ~len(x str) => 7; met ~time.Time(x int) => "T"; return str(1) + str(len("ab")) + time.Time(1)`)
	plain := compile(`return str(1) + " " + str(len("ab")) + " " + typeName(time.Time(1))`)
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				if ret, err := NewVM(static, hack).Run(); err != nil || ret.ToString() != "HACKHACKT" {
					t.Errorf("its own: %v %v", ret, err)
				}
				return
			}
			if ret, err := NewVM(static, plain).Run(); err != nil || ret.ToString() != "1 2 time" {
				t.Errorf("another VM's: %v %v", ret, err)
			}
		}(i)
	}
	wg.Wait()
	if static.Get(BuiltinStr) != strBefore || static.owner != nil {
		t.Fatal("the shared table changed")
	}
}

// A reference kept from before the VM's table became its own (l := len,
// then a change that makes it so) still reaches its copy: a method added
// through it the VM's own; the shared table's len as it was, other VMs at
// once (-race).
func TestKeptReferenceRemapped(t *testing.T) {
	b := NewBuiltins()
	static := b.Build()
	lenBefore := static.Get(BuiltinLen)
	compile := func(src string) *Bytecode {
		res, err := Compile(NewSymbolTable(b.NameSet), []byte(src), CompileOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return res.Bytecode
	}
	hack := compile(`l := len; met ~str(x []int) => "S"; addMethod(l, func(x str) => 7; override=true); return str(len("ab")) + str([1])`)
	plain := compile(`return str(len("ab"))`)
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				if ret, err := NewVM(static, hack).Run(); err != nil || ret.ToString() != "7S" {
					t.Errorf("its own through the kept reference: %v %v", ret, err)
				}
				return
			}
			if ret, err := NewVM(static, plain).Run(); err != nil || ret.ToString() != "2" {
				t.Errorf("another VM's: %v %v", ret, err)
			}
		}(i)
	}
	wg.Wait()
	if static.Get(BuiltinLen) != lenBefore {
		t.Fatal("the shared table's len changed")
	}
}

// A dict a host Set is its own, shared with its VMs on purpose: what a
// program writes in it the host reads after the run (a namespace of the
// process's — gad — is still each VM's).
func TestHostDictShared(t *testing.T) {
	shared := Dict{}
	b := NewBuiltins().Set("out", shared)
	if got := runWith(t, b, `o := out; o["x"] = 1; m := gad; m.mine = 2; return 1`); got != "1" {
		t.Fatal(got)
	}
	if shared["x"] != Int(1) {
		t.Fatalf("the host's dict not written: %v", shared)
	}
	if got := runWith(t, NewBuiltins(), `m := gad; return m.mine == nil`); got != "true" {
		t.Fatalf("gad's namespace shared: %s", got)
	}
}

// What is in a host's dict (shared with every VM on purpose) never takes a
// method nor a static from a VM — an error —; its data a program writes
// for the host as before.
func TestHostDictMembersNeverChanged(t *testing.T) {
	ty := NewType("hostType")
	fn := NewFunc("hostFn", nil)
	shared := Dict{"T": ty, "f": fn}
	b := NewBuiltins().Set("host", shared)
	for _, src := range []string{
		`h := host; addMethod(h.f, func(x int) => 1); return 1`,
		`h := host; T := h.T; T.x = 1; return 1`,
		`h := host; addMethod(h.T, func(x int) => 1); return 1`,
	} {
		if got := runWith(t, b, src); !strings.HasPrefix(got, "error") {
			t.Errorf("%s: %q", src, got)
		}
	}
	if ty.Static != nil && ty.Static["x"] != nil || fn.Methods.hasMethod {
		t.Fatal("a host's dict's member changed")
	}
	if got := runWith(t, b, `h := host; h["data"] = 3; return 1`); got != "1" || shared["data"] != Int(3) {
		t.Fatalf("the host's data: %q %v", got, shared["data"])
	}
}

// What a host shares is told by a snapshot of its builtins as they were
// built, at any depth — a function a program takes out of the host's dict
// first, one in a dict in it, a type in an array in it: never changed.
func TestHostSharedSnapshot(t *testing.T) {
	fn, deep, ty := NewFunc("fn", nil), NewFunc("deep", nil), NewType("listed")
	shared := Dict{"f": fn, "inner": Dict{"g": deep}, "list": Array{ty}}
	b := NewBuiltins().Set("host", shared)
	for _, src := range []string{
		`h := host; f := h.f; delete h.f; addMethod(f, func(x int) => 1); return 1`,
		`h := host; i := h.inner; addMethod(i.g, func(x int) => 1); return 1`,
		`h := host; T := h.list[0]; T.x = 1; return 1`,
	} {
		if got := runWith(t, b, src); !strings.HasPrefix(got, "error") {
			t.Errorf("%s: %q", src, got)
		}
	}
	if fn.Methods.hasMethod || deep.Methods.hasMethod || ty.Static != nil && ty.Static["x"] != nil {
		t.Fatal("a host's shared object changed")
	}
}

// The snapshot of what a host shares survives the VM's table becoming its
// own after a program took a function out of the host's dict: a change to
// a native between (making the table the VM's) never lets it change it.
func TestHostSnapshotSurvivesOwnTable(t *testing.T) {
	fn := NewFunc("fn", nil)
	shared := Dict{"f": fn, "kv": KeyValueArray{{K: Str("g"), V: NewFunc("g", nil)}}}
	b := NewBuiltins().Set("host", shared)
	src := `h := host; f := h.f; delete h.f; met ~str(x []int) => "S"; addMethod(f, func(x int) => 1); return 1`
	if got := runWith(t, b, src); !strings.HasPrefix(got, "error") {
		t.Fatalf("a host's function changed after the table became the VM's: %q", got)
	}
	if fn.Methods.hasMethod {
		t.Fatal("the host's function changed")
	}
	if _, ok := b.Build().hostShared[shared["kv"].(KeyValueArray)[0].V]; !ok {
		t.Fatal("a function in a host's key-value array not in the snapshot")
	}
}

// The snapshot kept by With; a deep nesting and a cycle in a host's
// containers walked (no depth cut, ending).
func TestHostSnapshotWithAndDepth(t *testing.T) {
	fn := NewFunc("deepest", nil)
	var nest Object = Dict{"f": fn}
	for i := 0; i < 100; i++ {
		nest = Array{nest}
	}
	cyc := Dict{}
	cyc["self"] = cyc
	kv := &KeyValue{K: Str("k")}
	kv.V = KeyValueArray{kv}
	b := NewBuiltins().Set("host", Dict{"nest": nest, "cyc": cyc, "kv": kv})
	b.Reserve("ctx")
	s := b.Build()
	if _, ok := s.hostShared[fn]; !ok {
		t.Fatal("a function 100 levels down not in the snapshot")
	}
	w, err := s.WithNames(map[string]Object{"ctx": Int(1)})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := w.hostShared[fn]; !ok {
		t.Fatal("With lost the snapshot")
	}
}
