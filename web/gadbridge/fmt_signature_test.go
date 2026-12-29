package gadbridge

import "testing"

// The formatter keeps the whole signature of a directive: its type parameters,
// what is nullable, what it returns.
func TestFormatGadxKeepsTheSignature(t *testing.T) {
	src := "@func id[T int|uint]( v? T,b? int=1 )   <x? T,y str>\n\t| {= v}\n\n" +
		"@comp c(a? int|str) <int|str?>\n\tp {= a}\n\n@func n() <int>\n\t| 1\n\n@main\n\t+c(nil)\n"
	res := FormatGadx(src, GadxFormatOptions{Indent: "\t"})
	if !res.OK {
		t.Fatalf("%+v", res.Diagnostics)
	}
	again := FormatGadx(res.Source, GadxFormatOptions{Indent: "\t"})
	if again.Source != res.Source {
		t.Fatalf("not stable:\n%s\n%s", res.Source, again.Source)
	}
	before, ok1 := GadxLowered(src)
	after, ok2 := GadxLowered(res.Source)
	if !ok1 || !ok2 || before != after {
		t.Fatalf("lowered differently:\n%s\n---\n%s\n---\n%s", res.Source, before, after)
	}
}
