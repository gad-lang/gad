package gad_test

import (
	"testing"

	. "github.com/gad-lang/gad"
)

// sort with a less function: its order; a less that fails, sort fails with
// its error — of an array, of a key-value array — never a panic on its
// answer that is none.
func TestSortLess(t *testing.T) {
	testExpectRun(t, `return sort([1, 3, 2]; less=(a, b) => a > b)`,
		nil, Array{Int(3), Int(2), Int(1)})
	testExpectRun(t, `return sort([[2, "b"], [1, "a"]]; less=(a, b) => a[1] < b[1])`,
		nil, Array{Array{Int(1), Str("a")}, Array{Int(2), Str("b")}})
	expectErrHas(t, `return sort([1, 3, 2]; less=(a, b) => nil[0])`, nil, "NotIndexable")
	expectErrHas(t, `return sort((;b=2, a=1, c=3); less=(a, b) => nil[0])`, nil, "NotIndexable")
}
