package gad_test

import (
	"fmt"

	"github.com/gad-lang/gad"
)

// A builtin of the host for every run: Set once, in the table the programs
// are compiled with (its id in the bytecode), each VM given a copy of it
// (Build).
func ExampleBuiltins_Set() {
	table := gad.NewBuiltins().Set("answer", gad.NewFunction("answer", func(gad.Call) (gad.Object, error) {
		return gad.Int(42), nil
	}))
	res, err := gad.Compile(gad.NewSymbolTable(table.NameSet), []byte(`return answer() + 1`), gad.CompileOptions{})
	if err != nil {
		panic(err)
	}
	ret, err := gad.NewVM(table.Build(), res.Bytecode).Run()
	fmt.Println(ret, err)
	// Output: 43 <nil>
}

// A builtin of a VM's context: Reserve gives its name an id in the table the
// program is compiled with; each run is given its object (With) — one
// program compiled once, run with each its context; the VMs it forks (a
// function called by reduce) have it too.
func ExampleBuiltins_Reserve() {
	table := gad.NewBuiltins()
	table.Reserve("limit")
	res, err := gad.Compile(gad.NewSymbolTable(table.NameSet),
		[]byte(`return reduce([1, 5, 10, 20], func(acc, x) => x <= limit ? acc + [x] : acc, [])`), gad.CompileOptions{})
	if err != nil {
		panic(err)
	}
	static := table.Build() // once, for every context
	for _, limit := range []int{5, 15} {
		ctx, err := static.WithNames(map[string]gad.Object{"limit": gad.Int(limit)})
		if err != nil {
			panic(err)
		}
		ret, err := gad.NewVM(ctx, res.Bytecode).Run()
		fmt.Println(limit, ret, err)
	}
	// not given: an error telling so
	_, err = gad.NewVM(static, res.Bytecode).Run()
	fmt.Println(err != nil)
	// Output:
	// 5 [1, 5] <nil>
	// 15 [1, 5, 10] <nil>
	// true
}

// What a program adds to a builtin — a method of str, of a module's type
// (time.Time) — stays in its VM's copy (Build, With): another VM's builtins
// as they were, even run at once.
func ExampleStaticBuiltins_With() {
	table := gad.NewBuiltins()
	table.Reserve("who")
	compile := func(src string) *gad.Bytecode {
		res, err := gad.Compile(gad.NewSymbolTable(table.NameSet), []byte(src), gad.CompileOptions{})
		if err != nil {
			panic(err)
		}
		return res.Bytecode
	}
	hack := compile(`met ~str(x int) => "HACK"; met ~time.Time(x int) => "T"; return who + ": " + str(1) + " " + time.Time(1)`)
	plain := compile(`return who + ": " + str(1) + " " + typeName(time.Time(1))`)
	static := table.Build()
	for _, p := range []struct {
		who string
		bc  *gad.Bytecode
	}{{"a", hack}, {"b", plain}} {
		ctx, _ := static.WithNames(map[string]gad.Object{"who": gad.Str(p.who)})
		ret, err := gad.NewVM(ctx, p.bc).Run()
		fmt.Println(ret, err)
	}
	// Output:
	// a: HACK T <nil>
	// b: 1 time <nil>
}
