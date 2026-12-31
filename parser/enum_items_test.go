package parser_test

import (
	"testing"

	"github.com/gad-lang/gad/parser/test"
)

// The items `*Parent` and `**Expr` of an enum are written back where they are.
func TestEnumItems(t *testing.T) {
	test.New(t, "enum C { *A, c, *[A, B]; **{k: 1}; ** load(1); **(; m, n=2); d = 3 }").
		Code("enum C {*A, c, *[A, B], **{ k: 1 }, **load(1), **(; m, n=2), d = 3}").
		IndentedCode("enum C {\n\t*A\n\tc\n\t*[A, B]\n\t**{ k: 1 }\n\t**load(1)\n\t**(;m, n=2)\n\td = 3\n}")
	test.New(t, "enum C {\n\t/// of A\n\t*A\n\t* m.B\n}").
		Code("enum C {*A, *m.B}")
	test.ExpectParseError(t, `enum C { [x=1] *A }`)
	test.ExpectParseError(t, `enum C { * }`)
}
