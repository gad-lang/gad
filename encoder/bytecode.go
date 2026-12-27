package encoder

import (
	"github.com/gad-lang/gad"
)

// EncodeBytecodeTo encodes given bc to w io.Writer.
func EncodeBytecodeTo(ctx *WriteContext, bc *gad.Bytecode) (ModulesSpec, error) {
	return nil, EncodeObject(ctx, bc)
}

// DecodeBytecodeFrom decodes *gad.Bytecode from given r io.Reader.
func DecodeBytecodeFrom(ctx *ReadContext) (*gad.Bytecode, error) {
	bc, err := DecodeT[*gad.Bytecode](ctx)
	if err == nil && bc != nil {
		// a program decoded: a pool of constants of its own
		bc.SetPool(gad.NewConstantsPool())
	}
	return bc, err
}
