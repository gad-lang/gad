package gad_test

import (
	"testing"

	. "github.com/gad-lang/gad"
)

// An instance reaches its ancestors' fields, methods and properties, not its
// parents' only (`C { *P }`, `P { *G }`): read, given to the constructor, set,
// a method of the grandparent reading its own; the nearest declaring a name
// is the one read.
func TestClassAncestors(t *testing.T) {
	const decls = `
		class G {
			g str = "g"; n int = 1
			methods { hi() => "hi " + this.g }
			props { up => this.g + "!" }
		}
		class P { *G; p int = 2; n int = 10 }
		class C { *P; c int = 3 }
		`
	testExpectRun(t, decls+`
		x := C()
		y := C(; g="y")
		y.g = "z"
		return [x.g, x.p, x.c, x.hi(), y.g, y.hi(), x.up, x.n]`,
		nil, Array{Str("g"), Int(2), Int(3), Str("hi g"), Str("z"), Str("hi z"), Str("g!"), Int(10)})
}
