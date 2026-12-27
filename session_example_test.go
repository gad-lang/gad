package gad_test

import (
	"context"
	"fmt"

	"github.com/gad-lang/gad"
)

// Programs one after another sharing their state in a Session: the first
// declares a variable; the second reads it, declares a function and adds a
// method to a builtin; the third uses them all — and a builtin of the host's
// context (Reserve/With).
func ExampleSession() {
	table := gad.NewBuiltins()
	table.Reserve("user")
	builtins, err := table.Build().WithNames(map[string]gad.Object{"user": gad.Str("ana")})
	if err != nil {
		panic(err)
	}
	s := gad.NewSession(builtins, gad.CompileOptions{}, nil)
	ctx := context.Background()
	for _, src := range []string{
		`total := 10`,
		`double := func(x) { return x * 2 }; met ~str(x []int) => "list"; total += 5; total`,
		`user + ": " + str(double(total)) + " " + str([1, 2])`,
	} {
		ret, err := s.Exec(ctx, []byte(src))
		fmt.Println(ret, err)
	}
	// Output:
	// nil <nil>
	// 15 <nil>
	// ana: 30 list <nil>
}

// Compile and Run apart: the programs of a session compiled first — kept,
// sent — and run after, in their order.
func ExampleSession_Compile() {
	s := gad.NewSession(nil, gad.CompileOptions{}, nil)
	var programs []*gad.Bytecode
	for _, src := range []string{`greet := func(n) { return "hi " + n }`, `greet("bob")`} {
		bc, err := s.Compile([]byte(src))
		if err != nil {
			panic(err)
		}
		programs = append(programs, bc)
	}
	var ret gad.Object
	for _, bc := range programs {
		ret, _ = s.Run(context.Background(), bc)
	}
	fmt.Println(ret)
	// a program of another session is never run
	_, err := gad.NewSession(nil, gad.CompileOptions{}, nil).Run(context.Background(), programs[1])
	fmt.Println(err != nil)
	// Output:
	// hi bob
	// true
}
