package gadx_test

import (
	"testing"

	"github.com/gad-lang/gad"
	"github.com/gad-lang/gad/gadx"
	"github.com/stretchr/testify/require"
)

// A directive returns the markup it builds, whatever type it declares: a
// ReturnFragment, never refused — in the code gadx makes of it too.
func TestElementsReturnFragment(t *testing.T) {
	var _ gad.ReturnFragment = (*gadx.Elements)(nil)

	f := &gad.CompiledFunction{ReturnVars: gad.ReturnVars{{TypesSymbols: gad.ParamType{
		{Name: "int", Index: int(gad.BuiltinInt), Scope: gad.ScopeBuiltin}}}}}
	res, err := gad.Compile(gad.NewSymbolTable(gad.NewBuiltins().NameSet), []byte("return 1"), gad.CompileOptions{})
	require.NoError(t, err)
	vm := gad.NewVM(gad.NewBuiltins().Build(), res.Bytecode)
	_, err = vm.Run()
	require.NoError(t, err)
	require.NoError(t, f.ValidateReturn(vm, &gadx.Elements{}))
	require.NoError(t, f.ValidateReturn(vm, gad.Int(1)))
	require.ErrorIs(t, f.ValidateReturn(vm, gad.Str("x")), gad.ErrIncompatibleAssign)
}
