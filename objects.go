// Copyright (c) 2020-2023 Ozan Hacıbekiroğlu.
// Use of this source code is governed by a MIT License
// that can be found in the LICENSE file.

package gad

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/gad-lang/gad/internal/compat"
	"github.com/gad-lang/gad/quote"
	"github.com/gad-lang/gad/repr"
	"github.com/gad-lang/gad/runehelper"
	"github.com/gad-lang/gad/token"
)

// Bool represents boolean values and implements Object interface.
type Bool bool

func (o Bool) Type() ObjectType {
	return TBool
}

func (o Bool) ToString() string {
	if o {
		return "true"
	}
	return "false"
}

// Equal implements Object interface.
func (o Bool) Equal(right Object) bool {
	if v, ok := right.(Bool); ok {
		return o == v
	}

	if v, ok := right.(Int); ok {
		return bool((o && v == 1) || (!o && v == 0))
	}

	if v, ok := right.(Uint); ok {
		return bool((o && v == 1) || (!o && v == 0))
	}
	return false
}

// IsFalsy implements Object interface.
func (o Bool) IsFalsy() bool { return bool(!o) }

// A Bool behaves as 0/1 in arithmetic, with the result type following the
// numeric right operand (Int or Uint). These implement the per-operator
// ObjectWith{Op}BinOperator interfaces.
func (o Bool) BinOpAdd(vm *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Int:
		return boolInt(o) + v, nil
	case Uint:
		return Uint(boolInt(o)) + v, nil
	case Bool:
		return o.BinOpAdd(vm, boolInt(v))
	}
	return nil, NewOperandTypeError(token.Add.String(), o.Type().Name(), right.Type().Name())
}

func (o Bool) BinOpSub(vm *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Int:
		return boolInt(o) - v, nil
	case Uint:
		return Uint(boolInt(o)) - v, nil
	case Bool:
		return o.BinOpSub(vm, boolInt(v))
	}
	return nil, NewOperandTypeError(token.Sub.String(), o.Type().Name(), right.Type().Name())
}

func (o Bool) BinOpMul(vm *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Int:
		return boolInt(o) * v, nil
	case Uint:
		return Uint(boolInt(o)) * v, nil
	case Bool:
		return o.BinOpMul(vm, boolInt(v))
	}
	return nil, NewOperandTypeError(token.Mul.String(), o.Type().Name(), right.Type().Name())
}

func (o Bool) BinOpQuo(vm *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Int:
		if v == 0 {
			return nil, ErrZeroDivision
		}
		return boolInt(o) / v, nil
	case Uint:
		if v == 0 {
			return nil, ErrZeroDivision
		}
		return Uint(boolInt(o)) / v, nil
	case Bool:
		return o.BinOpQuo(vm, boolInt(v))
	}
	return nil, NewOperandTypeError(token.Quo.String(), o.Type().Name(), right.Type().Name())
}

func (o Bool) BinOpRem(vm *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Int:
		return boolInt(o) % v, nil
	case Uint:
		return Uint(boolInt(o)) % v, nil
	case Bool:
		return o.BinOpRem(vm, boolInt(v))
	}
	return nil, NewOperandTypeError(token.Rem.String(), o.Type().Name(), right.Type().Name())
}

func (o Bool) BinOpAnd(vm *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Int:
		return boolInt(o) & v, nil
	case Uint:
		return Uint(boolInt(o)) & v, nil
	case Bool:
		return o.BinOpAnd(vm, boolInt(v))
	}
	return nil, NewOperandTypeError(token.And.String(), o.Type().Name(), right.Type().Name())
}

func (o Bool) BinOpOr(vm *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Int:
		return boolInt(o) | v, nil
	case Uint:
		return Uint(boolInt(o)) | v, nil
	case Bool:
		return o.BinOpOr(vm, boolInt(v))
	}
	return nil, NewOperandTypeError(token.Or.String(), o.Type().Name(), right.Type().Name())
}

func (o Bool) BinOpXor(vm *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Int:
		return boolInt(o) ^ v, nil
	case Uint:
		return Uint(boolInt(o)) ^ v, nil
	case Bool:
		return o.BinOpXor(vm, boolInt(v))
	}
	return nil, NewOperandTypeError(token.Xor.String(), o.Type().Name(), right.Type().Name())
}

func (o Bool) BinOpAndNot(vm *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Int:
		return boolInt(o) &^ v, nil
	case Uint:
		return Uint(boolInt(o)) &^ v, nil
	case Bool:
		return o.BinOpAndNot(vm, boolInt(v))
	}
	return nil, NewOperandTypeError(token.AndNot.String(), o.Type().Name(), right.Type().Name())
}

func (o Bool) BinOpShl(vm *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Int:
		return boolInt(o) << v, nil
	case Uint:
		return Uint(boolInt(o)) << v, nil
	case Bool:
		return o.BinOpShl(vm, boolInt(v))
	}
	return nil, NewOperandTypeError(token.Shl.String(), o.Type().Name(), right.Type().Name())
}

func (o Bool) BinOpShr(vm *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Int:
		return boolInt(o) >> v, nil
	case Uint:
		return Uint(boolInt(o)) >> v, nil
	case Bool:
		return o.BinOpShr(vm, boolInt(v))
	}
	return nil, NewOperandTypeError(token.Shr.String(), o.Type().Name(), right.Type().Name())
}

func (o Bool) BinOpLess(vm *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Int:
		return Bool(boolInt(o) < v), nil
	case Uint:
		return Bool(Uint(boolInt(o)) < v), nil
	case Bool:
		return o.BinOpLess(vm, boolInt(v))
	case *NilType:
		return False, nil
	}
	return nil, NewOperandTypeError(token.Less.String(), o.Type().Name(), right.Type().Name())
}

func (o Bool) BinOpLessEq(vm *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Int:
		return Bool(boolInt(o) <= v), nil
	case Uint:
		return Bool(Uint(boolInt(o)) <= v), nil
	case Bool:
		return o.BinOpLessEq(vm, boolInt(v))
	case *NilType:
		return False, nil
	}
	return nil, NewOperandTypeError(token.LessEq.String(), o.Type().Name(), right.Type().Name())
}

func (o Bool) BinOpGreater(vm *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Int:
		return Bool(boolInt(o) > v), nil
	case Uint:
		return Bool(Uint(boolInt(o)) > v), nil
	case Bool:
		return o.BinOpGreater(vm, boolInt(v))
	case *NilType:
		return True, nil
	}
	return nil, NewOperandTypeError(token.Greater.String(), o.Type().Name(), right.Type().Name())
}

func (o Bool) BinOpGreaterEq(vm *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Int:
		return Bool(boolInt(o) >= v), nil
	case Uint:
		return Bool(Uint(boolInt(o)) >= v), nil
	case Bool:
		return o.BinOpGreaterEq(vm, boolInt(v))
	case *NilType:
		return True, nil
	}
	return nil, NewOperandTypeError(token.GreaterEq.String(), o.Type().Name(), right.Type().Name())
}

// Format implements fmt.Formatter interface.
func (o Bool) Format(s fmt.State, verb rune) {
	format := compat.FmtFormatString(s, verb)
	fmt.Fprintf(s, format, bool(o))
}

type Flag bool

func (o Flag) Type() ObjectType {
	return TFlag
}

func (o Flag) ToString() string {
	if o {
		return "on"
	}
	return "off"
}

// Equal implements Object interface.
func (o Flag) Equal(right Object) bool {
	if v, ok := right.(Flag); ok {
		return o == v
	}
	return Bool(o).Equal(right)
}

// IsFalsy implements Object interface.
func (o Flag) IsFalsy() bool { return bool(!o) }

// A Flag behaves like its Bool value in operators; flagRHS normalizes a Flag
// right operand to a Bool so the operation runs on Bool.
func flagRHS(right Object) Object {
	if v, ok := right.(Flag); ok {
		return Bool(v)
	}
	return right
}

func (o Flag) BinOpAdd(vm *VM, right Object) (Object, error) {
	return Bool(o).BinOpAdd(vm, flagRHS(right))
}
func (o Flag) BinOpSub(vm *VM, right Object) (Object, error) {
	return Bool(o).BinOpSub(vm, flagRHS(right))
}
func (o Flag) BinOpMul(vm *VM, right Object) (Object, error) {
	return Bool(o).BinOpMul(vm, flagRHS(right))
}
func (o Flag) BinOpQuo(vm *VM, right Object) (Object, error) {
	return Bool(o).BinOpQuo(vm, flagRHS(right))
}
func (o Flag) BinOpRem(vm *VM, right Object) (Object, error) {
	return Bool(o).BinOpRem(vm, flagRHS(right))
}
func (o Flag) BinOpAnd(vm *VM, right Object) (Object, error) {
	return Bool(o).BinOpAnd(vm, flagRHS(right))
}
func (o Flag) BinOpOr(vm *VM, right Object) (Object, error) {
	return Bool(o).BinOpOr(vm, flagRHS(right))
}
func (o Flag) BinOpXor(vm *VM, right Object) (Object, error) {
	return Bool(o).BinOpXor(vm, flagRHS(right))
}
func (o Flag) BinOpAndNot(vm *VM, right Object) (Object, error) {
	return Bool(o).BinOpAndNot(vm, flagRHS(right))
}
func (o Flag) BinOpShl(vm *VM, right Object) (Object, error) {
	return Bool(o).BinOpShl(vm, flagRHS(right))
}
func (o Flag) BinOpShr(vm *VM, right Object) (Object, error) {
	return Bool(o).BinOpShr(vm, flagRHS(right))
}
func (o Flag) BinOpLess(vm *VM, right Object) (Object, error) {
	return Bool(o).BinOpLess(vm, flagRHS(right))
}
func (o Flag) BinOpLessEq(vm *VM, right Object) (Object, error) {
	return Bool(o).BinOpLessEq(vm, flagRHS(right))
}
func (o Flag) BinOpGreater(vm *VM, right Object) (Object, error) {
	return Bool(o).BinOpGreater(vm, flagRHS(right))
}
func (o Flag) BinOpGreaterEq(vm *VM, right Object) (Object, error) {
	return Bool(o).BinOpGreaterEq(vm, flagRHS(right))
}

// RawStr represents safe string values and implements Object interface.
type RawStr string

var (
	_ LengthGetter = RawStr("")
	_ ToWriter     = RawStr("")
)

func (o RawStr) Type() ObjectType {
	return TRawStr
}

func (o RawStr) ToString() string {
	return string(o)
}

func (o RawStr) Quoted() string {
	return quote.QuoteDelim(string(o), "`")
}

func (o RawStr) IsFalsy() bool {
	return len(o) == 0
}

func (o RawStr) Equal(right Object) bool {
	if v, ok := right.(RawStr); ok {
		return o == v
	}
	return false
}

func (o RawStr) IndexGet(_ *VM, index Object) (Object, error) {
	var idx int
	switch v := index.(type) {
	case Int:
		idx = int(v)
		if idx < 0 {
			idx = len(o) + idx
		}
	case Uint:
		idx = int(v)
	case Char:
		idx = int(v)
	default:
		return nil, NewIndexTypeError("int|uint|char", index.Type().Name())
	}
	if idx >= 0 && idx < len(o) {
		return Int(o[idx]), nil
	}
	return nil, ErrIndexOutOfBounds
}

// BinOpIn implements the `in` operator (ObjectWithInBinOperator): reports
// whether v occurs as a substring of o, like Str.BinOpIn.
func (o RawStr) BinOpIn(_ *VM, v Object) (Object, error) {
	return Bool(strings.Contains(string(o), v.ToString())), nil
}

// BinOpAdd concatenates; a non-string/Bytes operand is stringified
// (ObjectWithAddBinOperator).
func (o RawStr) BinOpAdd(_ *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Str:
		return o + RawStr(v), nil
	case RawStr:
		return o + v, nil
	case Bytes:
		var sb strings.Builder
		sb.WriteString(string(o))
		sb.Write(v)
		return Str(sb.String()), nil
	}
	return o + RawStr(right.ToString()), nil
}

func (o RawStr) BinOpLess(_ *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Str:
		return Bool(o < RawStr(v)), nil
	case RawStr:
		return Bool(o < v), nil
	case Bytes:
		return Bool(string(o) < string(v)), nil
	case *NilType:
		return False, nil
	}
	return nil, NewOperandTypeError(token.Less.String(), o.Type().Name(), right.Type().Name())
}

func (o RawStr) BinOpLessEq(_ *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Str:
		return Bool(o <= RawStr(v)), nil
	case RawStr:
		return Bool(o <= v), nil
	case Bytes:
		return Bool(string(o) <= string(v)), nil
	case *NilType:
		return False, nil
	}
	return nil, NewOperandTypeError(token.LessEq.String(), o.Type().Name(), right.Type().Name())
}

func (o RawStr) BinOpGreater(_ *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Str:
		return Bool(o > RawStr(v)), nil
	case RawStr:
		return Bool(o > v), nil
	case Bytes:
		return Bool(string(o) > string(v)), nil
	case *NilType:
		return True, nil
	}
	return nil, NewOperandTypeError(token.Greater.String(), o.Type().Name(), right.Type().Name())
}

func (o RawStr) BinOpGreaterEq(_ *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Str:
		return Bool(o >= RawStr(v)), nil
	case RawStr:
		return Bool(o >= v), nil
	case Bytes:
		return Bool(string(o) >= string(v)), nil
	case *NilType:
		return True, nil
	}
	return nil, NewOperandTypeError(token.GreaterEq.String(), o.Type().Name(), right.Type().Name())
}

// Length implements LengthGetter interface.
func (o RawStr) Length() int {
	return len(o)
}

// Format implements fmt.Formatter interface.
func (o RawStr) Format(s fmt.State, verb rune) {
	format := compat.FmtFormatString(s, verb)
	fmt.Fprintf(s, format, string(o))
}

func (o RawStr) WriteTo(_ *VM, w io.Writer) (int64, error) {
	n, err := w.Write([]byte(o))
	return int64(n), err
}

// Str represents string values and implements Object interface.
type Str string

var (
	_ LengthGetter = Str("")
)

func (o Str) Type() ObjectType {
	return TStr
}

func (o Str) ToString() string {
	return string(o)
}

func (o Str) Quoted() string {
	return strconv.Quote(string(o))
}

// IndexGet represents string values and implements Object interface.
func (o Str) IndexGet(_ *VM, index Object) (Object, error) {
	var idx int
	switch v := index.(type) {
	case Int:
		idx = int(v)
		if idx < 0 {
			idx = len(o) + idx
		}
	case Uint:
		idx = int(v)
	case Char:
		idx = int(v)
	default:
		return nil, NewIndexTypeError("int|uint|char", index.Type().Name())
	}
	if idx >= 0 && idx < len(o) {
		return Int(o[idx]), nil
	}
	return nil, ErrIndexOutOfBounds
}

// Equal implements Object interface.
func (o Str) Equal(right Object) bool {
	if v, ok := right.(Str); ok {
		return o == v
	}
	if v, ok := right.(Bytes); ok {
		return string(o) == string(v)
	}
	return false
}

// IsFalsy implements Object interface.
func (o Str) IsFalsy() bool { return len(o) == 0 }

// BinOpIn implements the `in` operator (ObjectWithInBinOperator): reports
// whether v occurs as a substring of o. A char needle matches its rune (so
// `'e' in "hello"`) and a str needle matches a substring (`"ell" in "hello"`);
// any other needle is compared by its string form, mirroring the `contains`
// builtin.
func (o Str) BinOpIn(_ *VM, v Object) (Object, error) {
	return Bool(strings.Contains(string(o), v.ToString())), nil
}

// BinOpAdd concatenates; a non-Str/Bytes operand is stringified
// (ObjectWithAddBinOperator).
func (o Str) BinOpAdd(_ *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Str:
		return o + v, nil
	case Bytes:
		var sb strings.Builder
		sb.WriteString(string(o))
		sb.Write(v)
		return Str(sb.String()), nil
	}
	return o + Str(right.ToString()), nil
}

func (o Str) BinOpLess(_ *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Str:
		return Bool(o < v), nil
	case Bytes:
		return Bool(string(o) < string(v)), nil
	case *NilType:
		return False, nil
	}
	return nil, NewOperandTypeError(token.Less.String(), o.Type().Name(), right.Type().Name())
}

func (o Str) BinOpLessEq(_ *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Str:
		return Bool(o <= v), nil
	case Bytes:
		return Bool(string(o) <= string(v)), nil
	case *NilType:
		return False, nil
	}
	return nil, NewOperandTypeError(token.LessEq.String(), o.Type().Name(), right.Type().Name())
}

func (o Str) BinOpGreater(_ *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Str:
		return Bool(o > v), nil
	case Bytes:
		return Bool(string(o) > string(v)), nil
	case *NilType:
		return True, nil
	}
	return nil, NewOperandTypeError(token.Greater.String(), o.Type().Name(), right.Type().Name())
}

func (o Str) BinOpGreaterEq(_ *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Str:
		return Bool(o >= v), nil
	case Bytes:
		return Bool(string(o) >= string(v)), nil
	case *NilType:
		return True, nil
	}
	return nil, NewOperandTypeError(token.GreaterEq.String(), o.Type().Name(), right.Type().Name())
}

// Length implements LengthGetter interface.
func (o Str) Length() int {
	return len(o)
}

// Format implements fmt.Formatter interface.
func (o Str) Format(s fmt.State, verb rune) {
	format := compat.FmtFormatString(s, verb)
	fmt.Fprintf(s, format, string(o))
}

// Bytes represents byte slice and implements Object interface.
type Bytes []byte

var (
	_ Object       = Bytes{}
	_ Copier       = Bytes{}
	_ LengthGetter = Bytes{}
)

func (o Bytes) Type() ObjectType {
	return TBytes
}

func (o Bytes) ToString() string {
	return string(o)
}

// Copy implements Copier interface.
func (o Bytes) Copy() Object {
	cp := make(Bytes, len(o))
	copy(cp, o)
	return cp
}

// IndexSet implements Object interface.
func (o Bytes) IndexSet(_ *VM, index, value Object) error {
	var idx int
	switch v := index.(type) {
	case Int:
		idx = int(v)
		if idx < 0 {
			idx = len(o) + idx
		}
	case Uint:
		idx = int(v)
	default:
		return NewIndexTypeError("int|uint", index.Type().Name())
	}

	if idx >= 0 && idx < len(o) {
		switch v := value.(type) {
		case Int:
			o[idx] = byte(v)
		case Uint:
			o[idx] = byte(v)
		default:
			return NewIndexValueTypeError(strconv.Itoa(idx), "int|uint", value.Type().Name())
		}
		return nil
	}
	return ErrIndexOutOfBounds
}

// IndexGet represents string values and implements Object interface.
func (o Bytes) IndexGet(_ *VM, index Object) (Object, error) {
	var idx int
	switch v := index.(type) {
	case Int:
		idx = int(v)
		if idx < 0 {
			idx = len(o) + idx
		}
	case Uint:
		idx = int(v)
	default:
		return nil, NewIndexTypeError("int|uint|char", index.Type().Name())
	}

	if idx >= 0 && idx < len(o) {
		return Int(o[idx]), nil
	}
	return nil, ErrIndexOutOfBounds
}

// Equal implements Object interface.
func (o Bytes) Equal(right Object) bool {
	if v, ok := right.(Bytes); ok {
		return string(o) == string(v)
	}

	if v, ok := right.(Str); ok {
		return string(o) == string(v)
	}
	return false
}

// IsFalsy implements Object interface.
func (o Bytes) IsFalsy() bool { return len(o) == 0 }

// Contains reports whether v (a byte-valued number/char in 0..255) is present
// in the bytes (`v in bytes`).
// BinOpIn implements the `in` operator (ObjectWithInBinOperator): reports
// whether the byte value v is present in o.
func (o Bytes) BinOpIn(_ *VM, v Object) (Object, error) {
	n, ok := ToGoInt64(v)
	if !ok || n < 0 || n > 255 {
		return False, nil
	}
	return Bool(bytes.IndexByte(o, byte(n)) >= 0), nil
}

// BinOpAdd appends Bytes or a Str to the bytes (ObjectWithAddBinOperator).
// BinOpAdd handles `bytes + v`: append a single byte value (int/uint/char) or
// concatenate the bytes of a bytes/str. A fresh backing array is always
// allocated so the operand is not mutated.
func (o Bytes) BinOpAdd(_ *VM, right Object) (Object, error) {
	base := o[:len(o):len(o)]
	switch v := right.(type) {
	case Bytes:
		return append(base, v...), nil
	case Str:
		return append(base, v...), nil
	case Int:
		return append(base, byte(v)), nil
	case Uint:
		return append(base, byte(v)), nil
	case Char:
		return append(base, byte(v)), nil
	}
	return nil, NewOperandTypeError(token.Add.String(), o.Type().Name(), right.Type().Name())
}

// BinOpInc handles `bytes ++ it`: extend with the bytes of a bytes/str or with
// the int/uint/char elements of an iterable.
func (o Bytes) BinOpInc(vm *VM, right Object) (Object, error) {
	base := o[:len(o):len(o)]
	switch v := right.(type) {
	case Bytes:
		return append(base, v...), nil
	case Str:
		return append(base, v...), nil
	}
	vals, err := ValuesOf(vm, right, &NamedArgs{})
	if err != nil {
		return nil, err
	}
	out := base
	for i, v := range vals {
		switch b := v.(type) {
		case Int:
			out = append(out, byte(b))
		case Uint:
			out = append(out, byte(b))
		case Char:
			out = append(out, byte(b))
		default:
			return nil, NewArgumentTypeError(strconv.Itoa(i+1), "int|uint|char", v.Type().Name())
		}
	}
	return out, nil
}

func (o Bytes) BinOpLess(_ *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Bytes:
		return Bool(bytes.Compare(o, v) == -1), nil
	case Str:
		return Bool(string(o) < string(v)), nil
	case *NilType:
		return False, nil
	}
	return nil, NewOperandTypeError(token.Less.String(), o.Type().Name(), right.Type().Name())
}

func (o Bytes) BinOpLessEq(_ *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Bytes:
		cmp := bytes.Compare(o, v)
		return Bool(cmp == 0 || cmp == -1), nil
	case Str:
		return Bool(string(o) <= string(v)), nil
	case *NilType:
		return False, nil
	}
	return nil, NewOperandTypeError(token.LessEq.String(), o.Type().Name(), right.Type().Name())
}

func (o Bytes) BinOpGreater(_ *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Bytes:
		return Bool(bytes.Compare(o, v) == 1), nil
	case Str:
		return Bool(string(o) > string(v)), nil
	case *NilType:
		return True, nil
	}
	return nil, NewOperandTypeError(token.Greater.String(), o.Type().Name(), right.Type().Name())
}

func (o Bytes) BinOpGreaterEq(_ *VM, right Object) (Object, error) {
	switch v := right.(type) {
	case Bytes:
		cmp := bytes.Compare(o, v)
		return Bool(cmp == 0 || cmp == 1), nil
	case Str:
		return Bool(string(o) >= string(v)), nil
	case *NilType:
		return True, nil
	}
	return nil, NewOperandTypeError(token.GreaterEq.String(), o.Type().Name(), right.Type().Name())
}

// Length implements LengthGetter interface.
func (o Bytes) Length() int {
	return len(o)
}

func (o Bytes) WriteTo(_ *VM, w io.Writer) (int64, error) {
	n, err := w.Write(o)
	return int64(n), err
}

func (o Bytes) ToStringF(w io.Writer) (err error) {
	if _, err = w.Write([]byte{'0', 'x'}); err == nil {
		_, err = hex.NewEncoder(w).Write(o)
	}
	return
}

type FunctionOption func(f *Function)

func FunctionWithParams(builder func(newParam func(name string) *ParamBuilder)) FunctionOption {
	return func(f *Function) {
		if f.Header == nil {
			f.Header = new(FunctionHeader)
		}
		f.Header.WithParams(builder)
	}
}

func FunctionWithNamedParams(builder func(newParam func(name string) *NamedParamBuilder)) FunctionOption {
	return func(f *Function) {
		if f.Header == nil {
			f.Header = new(FunctionHeader)
		}
		f.Header.WithNamedParams(builder)
	}
}

func FunctionWithReturnVars(builder func(newReturn func(name string, typ ...TypeAssigner))) FunctionOption {
	return func(f *Function) {
		if f.Header == nil {
			f.Header = new(FunctionHeader)
		}
		f.Header.WithReturnVars(builder)
	}
}

func FunctionWithUsage(usage string) FunctionOption {
	return func(f *Function) {
		f.Usage = usage
	}
}

func FunctionWithModule(spec *ModuleSpec) FunctionOption {
	return func(f *Function) {
		f.Module = spec
	}
}

// Function is a Go-implemented callable value: it wraps a Value handler behind
// the Object/CallerObject interfaces so native Go code can be exposed to Gad
// scripts. Build one with NewFunction and the fluent With* options rather than
// populating the fields directly:
//
//	fn := NewFunction("greet", func(c Call) (Object, error) { … }).
//		WithModule(mod).WithParamsPairs("name", TStr)
type Function struct {
	ObjectImpl
	// FuncName is the function's (unqualified) name, used in repr and errors.
	FuncName string
	// Usage is optional Markdown documentation shown by Doc().
	Usage string
	// Value is the Go handler invoked on each call.
	Value func(Call) (Object, error)
	// ToStringFunc, when set, overrides the default ToString rendering.
	ToStringFunc func() string
	// Header declares the parameter signature (names/types); it drives argument
	// dispatch and appears in repr. Set it via WithParams/WithParamsPairs.
	Header *FunctionHeader
	// pt caches the Header's parameter types for dispatch.
	pt ParamsTypes
	// Meta is the function's `[k=v, …]` metadata (or nil); read as `fn.@meta`.
	Meta KeyValueArray
	// Module qualifies the function's name (e.g. mod.greet) and scopes it to a
	// builtin namespace; set with WithModule.
	Module *ModuleSpec
}

func (f *Function) SetModule(m *ModuleSpec) {
	f.Module = m
}

func (f *Function) GetModule() *ModuleSpec {
	return f.Module
}

func NewFunction(name string, v func(Call) (Object, error), opt ...FunctionOption) *Function {
	f := &Function{FuncName: name, Value: v}
	for _, opt := range opt {
		opt(f)
	}
	return f
}

func (f *Function) WithHeader(do func(h *FunctionHeader)) *Function {
	f.Header = &FunctionHeader{}
	do(f.Header)
	return f
}

func (f *Function) WithParams(builder func(newParam func(name string) *ParamBuilder)) *Function {
	return f.WithHeader(func(h *FunctionHeader) {
		h.WithParams(builder)
	})
}

func (f *Function) WithParamsPairs(nameAndType ...any) *Function {
	return f.WithParams(func(newParam func(name string) *ParamBuilder) {
		for i := 0; i < len(nameAndType); i += 2 {
			p := newParam(nameAndType[i].(string))

			switch typ := nameAndType[i+1].(type) {
			case ObjectTypes:
				p.Type(typ...)
			case ObjectType:
				p.Type(typ)
			default:
				panic("unknown type")
			}
		}
	})
}

func (f *Function) WithOption(opt ...FunctionOption) *Function {
	for _, o := range opt {
		o(f)
	}
	return f
}

func (f *Function) Name() string {
	return f.FuncName
}

func (f *Function) ParamTypes() (types ParamsTypes) {
	if f.pt == nil {
		if f.Header != nil {
			f.pt = f.Header.ParamTypes()
		}
	}
	return f.pt
}

func (f *Function) ReturnVars() ReturnVars {
	if f.Header != nil {
		return f.Header.ReturnVars
	}
	return nil
}

func (f *Function) String() string {
	s := f.Name()
	if f.Header != nil {
		s += f.Header.String()
	} else {
		s += "(⋅⋅⋅)"
	}
	return s
}

var _ Object = (*Function)(nil)

func (*Function) Type() ObjectType {
	return TFunction
}

func (f *Function) ToString() string {
	if f.ToStringFunc != nil {
		return f.ToStringFunc()
	}
	return fmt.Sprintf(ReprQuote("function %s"), f.String())
}

// Copy implements Copier interface.
func (f Function) Copy() Object {
	cp := &f
	return cp
}

// Equal implements Object interface.
func (f *Function) Equal(right Object) bool {
	v, ok := right.(*Function)
	if !ok {
		return false
	}
	return v == f
}

// IsFalsy implements Object interface.
func (*Function) IsFalsy() bool { return false }

// funcHeaderReflect answers the `@args`/`@nargs`/`@ret` reflection keys from a
// function header (shared by Function and BuiltinFunction, which carry a
// *FunctionHeader). h may be nil (no declared signature).
func funcHeaderReflect(h *FunctionHeader, key string) (Object, bool) {
	switch key {
	case "@args":
		out := Array{}
		if h != nil {
			for _, p := range h.Params.Items {
				out = append(out, Str(p.Name))
			}
		}
		return out, true
	case "@nargs":
		out := Array{}
		if h != nil {
			for _, p := range h.NamedParams.Items {
				out = append(out, Str(p.Name))
			}
		}
		return out, true
	case "@ret":
		if h == nil {
			return Str(""), true
		}
		return Str(h.ReturnVars.String()), true
	}
	return nil, false
}

// IndexGet implements the function reflection keys `@name`, `@args`, `@nargs`,
// `@ret` and `@meta` (the metadata as a key-value array, empty when none).
func (f *Function) IndexGet(_ *VM, index Object) (Object, error) {
	key := index.ToString()
	switch key {
	case "@name":
		return Str(f.FuncName), nil
	case "@meta":
		return metaObject(f.Meta), nil
	}
	if v, ok := funcHeaderReflect(f.Header, key); ok {
		return v, nil
	}
	return nil, ErrInvalidIndex.NewError(index.ToString())
}

func (f *Function) Call(call Call) (Object, error) {
	return f.Value(call)
}

var (
	_ CallerObject = (*BuiltinFunction)(nil)
)

type BuiltinFunctionOption func(f *BuiltinFunction)

func BuiltinFunctionWithModule(module *ModuleSpec) BuiltinFunctionOption {
	return func(f *BuiltinFunction) {
		f.Module = module
	}
}

func BuiltinFunctionWithHeader(do func(h *FunctionHeader)) BuiltinFunctionOption {
	return func(f *BuiltinFunction) {
		f.Header = &FunctionHeader{}
		do(f.Header)
	}
}

// BuiltinFunction is a runtime-provided callable registered in the builtins
// table (see BuiltinObjects / BuiltinsMap). It behaves like Function but is part
// of the interpreter's standard environment rather than user code. Build one
// with NewBuiltinFunction and the fluent With* options:
//
//	fn := NewBuiltinFunction("binOpAdd", func(c Call) (Object, error) { … }).
//		WithModule(gadModuleSpec).WithParamsPairs("left", TAny, "right", TAny)
//
// A BuiltinFunction holds a single handler; to accept typed method overloads
// (via `met`/AddMethod) it is promoted to a BuiltinFunctionWithMethods.
type BuiltinFunction struct {
	ObjectImpl
	// Module qualifies the function's name (e.g. gad.binOpAdd) and scopes it to
	// a builtin namespace; set with WithModule.
	Module *ModuleSpec
	// FuncName is the function's (unqualified) name, used in repr and errors.
	FuncName string
	// Value is the Go handler invoked on each call.
	Value func(Call) (Object, error)
	// Header declares the parameter signature (names/types); it drives argument
	// dispatch and appears in repr. Set it via WithParams/WithParamsPairs.
	Header *FunctionHeader
	// AcceptMethodsDisabled prevents the function from being promoted to a
	// method-bearing builtin (no `met`/AddMethod overloads allowed).
	AcceptMethodsDisabled bool
	// Usage is optional Markdown documentation shown by Doc().
	Usage string
	// Meta is the function's `[k=v, …]` metadata (or nil); read as `fn.@meta`.
	Meta KeyValueArray
}

// IndexGet implements the function reflection keys `@name`, `@args`, `@nargs`,
// `@ret` and `@meta` for a builtin function.
func (f *BuiltinFunction) IndexGet(_ *VM, index Object) (Object, error) {
	key := index.ToString()
	switch key {
	case "@name":
		return Str(f.FuncName), nil
	case "@meta":
		return metaObject(f.Meta), nil
	}
	if v, ok := funcHeaderReflect(f.Header, key); ok {
		return v, nil
	}
	return nil, ErrInvalidIndex.NewError(index.ToString())
}

func NewBuiltinFunction(name string, value func(Call) (Object, error), opt ...BuiltinFunctionOption) *BuiltinFunction {
	f := &BuiltinFunction{FuncName: name, Value: value}
	for _, option := range opt {
		option(f)
	}
	return f
}

func (f *BuiltinFunction) Doc() string {
	var buf strings.Builder
	buf.WriteString("# ")
	buf.WriteString(f.FuncName)

	if f.Header != nil {
		buf.WriteString(f.Header.String())
	} else {
		buf.WriteString("(...)")
	}

	if f.Module != nil {
		fmt.Fprintf(&buf, "\n\n**Module:** [%s](/modules/%[1]s)", f.Module.Name)
	}

	if len(f.Usage) > 0 {
		buf.WriteString("\n\n")
		buf.WriteString(f.Usage)
	}
	return buf.String()
}

func (f *BuiltinFunction) WithModule(module *ModuleSpec) *BuiltinFunction {
	f.Module = module
	return f
}

func (f *BuiltinFunction) WithHeader(do func(h *FunctionHeader)) *BuiltinFunction {
	f.Header = &FunctionHeader{}
	do(f.Header)
	return f
}

func (f *BuiltinFunction) WithParams(builder func(newParam func(name string) *ParamBuilder)) *BuiltinFunction {
	return f.WithHeader(func(h *FunctionHeader) {
		h.WithParams(builder)
	})
}

func (f *BuiltinFunction) WithParamsPairs(nameAndType ...any) *BuiltinFunction {
	return f.WithParams(func(newParam func(name string) *ParamBuilder) {
		for i := 0; i < len(nameAndType); i += 2 {
			p := newParam(nameAndType[i].(string))

			switch typ := nameAndType[i+1].(type) {
			case ObjectTypes:
				p.Type(typ...)
			case ObjectType:
				p.Type(typ)
			default:
				panic("unknown type")
			}
		}
	})
}

func (*BuiltinFunction) Type() ObjectType {
	return TBuiltinFunction
}

func (f *BuiltinFunction) Name() string {
	return f.FuncName
}

func (f *BuiltinFunction) String() string {
	return f.ToString()
}

func (f *BuiltinFunction) ToString() string {
	var header string
	if f.Header != nil {
		header = f.Header.String()
	}
	return fmt.Sprintf(ReprQuote("builtinFunction: %s%s"), f.FuncName, header)
}

func (f *BuiltinFunction) ParamTypes() ParamsTypes {
	if f.Header != nil {
		return f.Header.ParamTypes()
	}
	return nil
}

func (f *BuiltinFunction) ReturnVars() ReturnVars {
	if f.Header != nil {
		return f.Header.ReturnVars
	}
	return nil
}

// Copy implements Copier interface.
func (f *BuiltinFunction) Copy() Object {
	return &BuiltinFunction{
		FuncName: f.FuncName,
		Value:    f.Value,
	}
}

// Equal implements Object interface.
func (f *BuiltinFunction) Equal(right Object) bool {
	v, ok := right.(*BuiltinFunction)
	if !ok {
		return false
	}
	return v == f
}

// IsFalsy implements Object interface.
func (*BuiltinFunction) IsFalsy() bool { return false }

func (f *BuiltinFunction) Call(c Call) (Object, error) {
	return f.Value(c)
}

func (f *BuiltinFunction) MethodsDisabled() bool {
	return f.AcceptMethodsDisabled
}

var (
	_ CallerObject = (*BuiltinFunctionWithMethods)(nil)
)

type BuiltinFunctionWithMethods struct {
	*FuncSpec
	name   string
	Module *ModuleSpec
}

func NewBuiltinFunctionWithMethods(name string, module *ModuleSpec) *BuiltinFunctionWithMethods {
	b := &BuiltinFunctionWithMethods{Module: module, name: name}
	b.FuncSpec = NewFuncSpec(b)
	return b
}

func (f *BuiltinFunctionWithMethods) Type() ObjectType {
	return TBuiltinFunction
}

func (f *BuiltinFunctionWithMethods) Equal(right Object) bool {
	return f == right
}

func (f BuiltinFunctionWithMethods) Copy() Object {
	cp := &f
	cp.FuncSpec = cp.FuncSpec.CopyWithTarget(cp)
	return cp
}

func (f *BuiltinFunctionWithMethods) GetModule() *ModuleSpec {
	return f.Module
}

func (f *BuiltinFunctionWithMethods) Name() string {
	return f.name
}

func (f *BuiltinFunctionWithMethods) FullName() string {
	if f.Module != nil {
		return f.Module.Name + "." + f.name
	}
	return f.name
}

func (f *BuiltinFunctionWithMethods) FuncSpecName() string {
	return "builtin function " + ReprQuote(f.FullName())
}

func (f *BuiltinFunctionWithMethods) ToString() string {
	return f.String()
}

func (f *BuiltinFunctionWithMethods) String() string {
	return string(MustToStr(nil, f))
}

func (f *BuiltinFunctionWithMethods) Print(state *PrinterState) (err error) {
	return f.PrintFuncWrapper(state, f)
}

// Array represents array of objects and implements Object interface.
type Array []Object

// rawPropContainer marks Array as a RawPropContainer: element access returns
// stored values verbatim (a *Prop element is the value, not an accessor).
func (Array) rawPropContainer() {}

var (
	_ Object                          = (Array)(nil)
	_ RawPropContainer                = (Array)(nil)
	_ LengthGetter                    = (Array)(nil)
	_ ToArrayAppenderObject           = (Array)(nil)
	_ DeepCopier                      = (Array)(nil)
	_ Copier                          = (Array)(nil)
	_ Sorter                          = (Array)(nil)
	_ KeysGetter                      = (Array)(nil)
	_ ItemsGetter                     = (Array)(nil)
	_ ObjectWithAddSelfAssignOperator = (Array)(nil)
	_ ObjectWithIncSelfAssignOperator = (Array)(nil)
	_ Printabler                      = (Array)(nil)
)

func (o Array) Type() ObjectType {
	return TArray
}

func (o Array) Format(f fmt.State, verb rune) {
	switch verb {
	case 'v':
		f.Write([]byte(o.ToString()))
	}
}

func (o Array) ToString() string {
	return ArrayToString(len(o), func(i int) Object {
		return o[i]
	})
}

func (o Array) Print(state *PrinterState) (err error) {
	if state.IsRepr {
		defer state.WrapReprString(TArray.Name())()
	}
	return o.PrintObject(state, nil)
}

func (o Array) PrintObject(state *PrinterState, obj Object) (err error) {
	if obj != nil && state.IsRepr {
		defer state.WrapRepr(obj)()
	}
	return state.PrintArray(o.Length(), func(i int) (Object, error) {
		return o[i], nil
	})
}

func (o Array) ToInterface(vm *VM) any {
	return o.ToAnyArray(vm)
}

func (o Array) ToAnyArray(vm *VM) []any {
	oi := make([]any, len(o))
	for i, v := range o {
		oi[i] = vm.ToInterface(v)
	}
	return oi
}

// Copy implements Copier interface.
func (o Array) Copy() Object {
	cp := make(Array, len(o))
	copy(cp, o)
	return cp
}

// DeepCopy implements DeepCopier interface.
func (o Array) DeepCopy(vm *VM) (_ Object, err error) {
	cp := make(Array, len(o))
	for i, v := range o {
		if v, err = DeepCopy(vm, v); err != nil {
			return
		}
		cp[i] = v
	}
	return cp, nil
}

// IndexSet implements Object interface.
func (o Array) IndexSet(_ *VM, index, value Object) error {
	switch v := index.(type) {
	case Int:
		idx := int(v)
		if idx < 0 {
			idx = len(o) + idx
		}
		if idx >= 0 && idx < len(o) {
			o[idx] = value
			return nil
		}
		return ErrIndexOutOfBounds
	case Uint:
		idx := int(v)
		if idx >= 0 && idx < len(o) {
			o[idx] = value
			return nil
		}
		return ErrIndexOutOfBounds
	}
	return NewIndexTypeError("int|uint", index.Type().Name())
}

// IndexGet implements Object interface.
func (o Array) IndexGet(_ *VM, index Object) (Object, error) {
	switch v := index.(type) {
	case Int:
		idx := int(v)
		if idx < 0 {
			idx = len(o) + idx
		}
		if idx >= 0 && idx < len(o) {
			return o[idx], nil
		}
		return nil, ErrIndexOutOfBounds
	case Uint:
		idx := int(v)
		if idx >= 0 && idx < len(o) {
			return o[idx], nil
		}
		return nil, ErrIndexOutOfBounds
	}
	return nil, NewIndexTypeError("int|uint", index.Type().Name())
}

// Equal implements Object interface.
func (o Array) Equal(right Object) bool {
	v, ok := right.(Array)
	if !ok {
		// the size of a level of an array type (@size) is an array of three
		if s, isSize := right.(*ArraySize); isSize {
			return o.Equal(s.Array())
		}
		return false
	}

	if len(o) != len(v) {
		return false
	}

	for i := range o {
		if !o[i].Equal(v[i]) {
			return false
		}
	}
	return true
}

// IsFalsy implements Object interface.
func (o Array) IsFalsy() bool { return len(o) == 0 }

// Contains reports whether v equals an element of the array (`v in array`).
// BinOpIn implements the `in` operator (ObjectWithInBinOperator): reports
// whether v is an element of o.
func (o Array) BinOpIn(_ *VM, v Object) (Object, error) {
	for _, e := range o {
		if e.Equal(v) {
			return True, nil
		}
	}
	return False, nil
}

// BinOpAdd appends right to the array (ObjectWithAddBinOperator): an iterable
// extends it, any other value (including strings) is appended as one element.
func (o Array) BinOpAdd(vm *VM, right Object) (_ Object, err error) {
	var arr Array
	switch t := right.(type) {
	case Str, RawStr:
		arr = make(Array, 0, len(o)+1)
		arr = append(arr, o...)
		arr = append(arr, t)
	case Iterabler:
		var values Array
		if values, err = ValuesOf(vm, t, &NamedArgs{}); err != nil {
			return
		}
		arr = make(Array, 0, len(o)+len(values))
		arr = append(arr, o...)
		arr = append(arr, values...)
	default:
		arr = make(Array, 0, len(o)+1)
		arr = append(arr, o...)
		arr = append(arr, t)
	}
	return arr, nil
}

// Arrays compare as Python's lists: by their first items that differ (`==`),
// with the operator; else the shorter (a prefix) first. An array orders after
// nil.
func (o Array) BinOpLess(vm *VM, right Object) (Object, error) {
	return arrayCompare(vm, token.Less, o, right)
}

func (o Array) BinOpLessEq(vm *VM, right Object) (Object, error) {
	return arrayCompare(vm, token.LessEq, o, right)
}

func (o Array) BinOpGreater(vm *VM, right Object) (Object, error) {
	return arrayCompare(vm, token.Greater, o, right)
}

func (o Array) BinOpGreaterEq(vm *VM, right Object) (Object, error) {
	return arrayCompare(vm, token.GreaterEq, o, right)
}

// arrayCompare is `o tok right` of an array: an array (a typed one's items)
// compares as a sequence, nil orders first.
func arrayCompare(vm *VM, tok token.Token, o Array, right Object) (Object, error) {
	switch r := right.(type) {
	case Array:
		return compareSequences(vm, tok, o, r)
	case *TypedArray:
		return compareSequences(vm, tok, o, r.Items)
	}
	return binCmpAfterNil(tok, o, right)
}

func (o Array) AppendToArray(arr Array) Array {
	return append(arr, o...)
}

// Length implements LengthGetter interface.
func (o Array) Length() int {
	return len(o)
}

func (o Array) Keys() (arr Array) {
	arr = make(Array, len(o))
	for i := range o {
		arr[i] = Int(i)
	}
	return arr
}

func (o Array) Items(_ *VM, cb ItemsGetterCallback) (err error) {
	for i, v := range o {
		if err = cb(i, &KeyValue{Int(i), v}); err != nil {
			return
		}
	}
	return
}

func (o Array) Sort(vm *VM, less CallerObject) (_ Object, err error) {
	if less == nil {
		sort.Slice(o, func(i, j int) bool {
			v, e := BinaryOp(vm, token.Less, o[i], o[j])
			if e != nil && err == nil {
				err = e
				return false
			}
			if v != nil {
				return !v.IsFalsy()
			}
			return false
		})
	} else {
		var (
			args   = Array{Nil, Nil}
			caller VMCaller
		)

		if caller, err = NewInvoker(vm, less).Caller(Args{args}, nil); err != nil {
			return
		}

		sort.Slice(o, func(i, j int) bool {
			return lessCall(caller, args, o[i], o[j], &err)
		})
	}
	return o, err
}

// lessCall says a is less than b by the caller of a less function (args, its
// arguments): its answer. Its first error is kept in err — no other call
// made then —, and a call that fails or answers nothing is false: sort then
// returns the error, never a nil answer read.
func lessCall(caller VMCaller, args Array, a, b Object, err *error) bool {
	if *err != nil {
		return false
	}
	args[0], args[1] = a, b
	ret, e := caller.Call()
	if e != nil {
		*err = e
		return false
	}
	return ret != nil && !ret.IsFalsy()
}

func (o Array) SortReverse(vm *VM) (_ Object, err error) {
	sort.Slice(o, func(i, j int) bool {
		v, e := BinaryOp(vm, token.Less, o[j], o[i])
		if e != nil && err == nil {
			err = e
			return false
		}
		if v != nil {
			return !v.IsFalsy()
		}
		return false
	})
	return o, err
}

func (o *Array) Append(_ *VM, items ...Object) error {
	*o = append(*o, items...)
	return nil
}

func (o Array) AppendObjects(_ *VM, items ...Object) (Object, error) {
	o = append(o, items...)
	return o, nil
}

// SelfAssignOpAdd handles `arr += v`: append the single value v.
func (o Array) SelfAssignOpAdd(_ *VM, value Object) (Object, error) {
	return append(o, value), nil
}

// SelfAssignOpInc handles `arr ++= v`: append the elements of v (spread).
//
// Performance note: for `arr ++= a, b, c` the VM may pass v as an Array that
// BORROWS the evaluation stack (the fused OpSelfAssignN opcode), to avoid
// building an intermediate array. This handler must therefore only READ v and
// must not retain it — ValuesOf + append copy the elements out, which is safe.
// Keep that contract if you change this method (see doc/embedding.md).
func (o Array) SelfAssignOpInc(vm *VM, value Object) (Object, error) {
	other, err := ValuesOf(vm, value, &NamedArgs{})
	if err != nil {
		return nil, err
	}
	return append(o, other...), nil
}

// BinOpInc handles `arr ++ v`: return a new array with the elements of v
// appended (spread). Unlike `arr + v`, which appends a non-iterable v as a
// single element, `++` requires v to be iterable and flattens it.
func (o Array) BinOpInc(vm *VM, right Object) (Object, error) {
	other, err := ValuesOf(vm, right, &NamedArgs{})
	if err != nil {
		return nil, err
	}
	arr := make(Array, 0, len(o)+len(other))
	arr = append(arr, o...)
	arr = append(arr, other...)
	return arr, nil
}

// ObjectPtr represents a pointer variable.
type ObjectPtr struct {
	ObjectImpl
	Value *Object
}

var (
	_ Object     = (*ObjectPtr)(nil)
	_ Copier     = (*ObjectPtr)(nil)
	_ DeepCopier = (*ObjectPtr)(nil)
)

func (o *ObjectPtr) Type() ObjectType {
	return TObjectPtr
}

func (o *ObjectPtr) ToString() string {
	var v Object
	if o.Value != nil {
		v = *o.Value
	}
	return fmt.Sprintf(ReprQuote("objectPtr:%v"), v)
}

// Copy implements Copier interface.
func (o *ObjectPtr) Copy() Object {
	return o
}

// DeepCopy implements DeepCopier interface.
func (o *ObjectPtr) DeepCopy(*VM) (Object, error) {
	return o, nil
}

// IsFalsy implements Object interface.
func (o *ObjectPtr) IsFalsy() bool {
	return o.Value == nil
}

// Equal implements Object interface.
func (o *ObjectPtr) Equal(x Object) bool {
	return o == x
}

// binOp forwards a binary operator to the pointed-to value's dispatch. The
// per-operator methods below delegate to it so *ObjectPtr supports every
// operator its target does.
func (o *ObjectPtr) binOp(vm *VM, tok token.Token, right Object) (Object, error) {
	if o.Value == nil {
		return nil, errors.New("nil pointer")
	}
	return BinaryOp(vm, tok, *o.Value, right)
}

func (o *ObjectPtr) BinOpAdd(vm *VM, right Object) (Object, error) {
	return o.binOp(vm, token.Add, right)
}
func (o *ObjectPtr) BinOpSub(vm *VM, right Object) (Object, error) {
	return o.binOp(vm, token.Sub, right)
}
func (o *ObjectPtr) BinOpMul(vm *VM, right Object) (Object, error) {
	return o.binOp(vm, token.Mul, right)
}
func (o *ObjectPtr) BinOpPow(vm *VM, right Object) (Object, error) {
	return o.binOp(vm, token.Pow, right)
}
func (o *ObjectPtr) BinOpQuo(vm *VM, right Object) (Object, error) {
	return o.binOp(vm, token.Quo, right)
}
func (o *ObjectPtr) BinOpRem(vm *VM, right Object) (Object, error) {
	return o.binOp(vm, token.Rem, right)
}
func (o *ObjectPtr) BinOpAnd(vm *VM, right Object) (Object, error) {
	return o.binOp(vm, token.And, right)
}
func (o *ObjectPtr) BinOpOr(vm *VM, right Object) (Object, error) {
	return o.binOp(vm, token.Or, right)
}
func (o *ObjectPtr) BinOpXor(vm *VM, right Object) (Object, error) {
	return o.binOp(vm, token.Xor, right)
}
func (o *ObjectPtr) BinOpAndNot(vm *VM, right Object) (Object, error) {
	return o.binOp(vm, token.AndNot, right)
}
func (o *ObjectPtr) BinOpShl(vm *VM, right Object) (Object, error) {
	return o.binOp(vm, token.Shl, right)
}
func (o *ObjectPtr) BinOpShr(vm *VM, right Object) (Object, error) {
	return o.binOp(vm, token.Shr, right)
}
func (o *ObjectPtr) BinOpLess(vm *VM, right Object) (Object, error) {
	return o.binOp(vm, token.Less, right)
}
func (o *ObjectPtr) BinOpLessEq(vm *VM, right Object) (Object, error) {
	return o.binOp(vm, token.LessEq, right)
}
func (o *ObjectPtr) BinOpGreater(vm *VM, right Object) (Object, error) {
	return o.binOp(vm, token.Greater, right)
}
func (o *ObjectPtr) BinOpGreaterEq(vm *VM, right Object) (Object, error) {
	return o.binOp(vm, token.GreaterEq, right)
}

// CanCall implements Object interface.
func (o *ObjectPtr) CanCall() bool {
	if o.Value == nil {
		return false
	}
	return Callable(*o.Value)
}

// Call implements Object interface.
func (o *ObjectPtr) Call(c Call) (Object, error) {
	if o.Value == nil {
		return nil, errors.New("nil pointer")
	}
	return (*o.Value).(CallerObject).Call(c)
}

// Dict represents map of objects and implements Object interface.
type Dict map[string]Object

var (
	_ Object            = Dict{}
	_ Copier            = Dict{}
	_ IndexDeleter      = Dict{}
	_ LengthGetter      = Dict{}
	_ KeysGetter        = Dict{}
	_ ValuesGetter      = Dict{}
	_ ItemsGetter       = Dict{}
	_ Printabler        = Dict{}
	_ StringIndexSetter = Dict{}
)

func (o Dict) Type() ObjectType {
	return TDict
}

func (o Dict) Format(f fmt.State, verb rune) {
	switch verb {
	case 'v':
		f.Write([]byte(o.ToString()))
	}
}

func (o Dict) ToInterface(vm *VM) any {
	return o.ToInterfaceMap(vm)
}

func (o Dict) ToInterfaceMap(vm *VM) (m map[string]any) {
	m = make(map[string]any, len(o))
	for s, obj := range o {
		m[s] = vm.ToInterface(obj)
	}
	return m
}

func (o Dict) Filter(f func(k string, v Object) bool) Dict {
	cp := Dict{}
	for k, v := range o {
		if f(k, v) {
			cp[k] = v
		}
	}
	return cp
}

// Print prints object writing output to out writer.
// Options:
// - anonymous flag: include anonymous fields.
// - zeros flag: include zero fields.
// - sortKeys int = 0: fields sorting. 1: ASC, 2: DESC.
func (o Dict) Print(state *PrinterState) (err error) {
	return o.PrintObject(state, o)
}

func (o Dict) PrintObject(state *PrinterState, dot Object) (err error) {
	if dot != nil && state.IsRepr {
		defer state.WrapRepr(dot)()
	}

	var entries PrintStateDictEntries

	for name, value := range o {
		entries = append(entries, &PrintStateDictEntry{name, value})
	}

	return state.PrintDictEntries(entries)
}

func (o Dict) ToString() string {
	var sb strings.Builder
	sb.WriteString("{")
	last := len(o) - 1
	i := 0

	var keys []string
	for k := range o {
		keys = append(keys, k)
	}

	sort.Strings(keys)

	for _, k := range keys {
		if runehelper.IsIdentifierRunes([]rune(k)) {
			sb.WriteString(k)
		} else {
			sb.WriteString(strconv.Quote(k))
		}
		sb.WriteString(": ")
		sb.WriteString(ToCode(o[k]))
		if i != last {
			sb.WriteString(", ")
		}
		i++
	}

	sb.WriteString("}")
	return sb.String()
}

// Copy implements Copier interface.
func (o Dict) Copy() Object {
	cp := make(Dict, len(o))
	for k, v := range o {
		cp[k] = v
	}
	return cp
}

// DeepCopy implements DeepCopier interface.
func (o Dict) DeepCopy(vm *VM) (_ Object, err error) {
	cp := make(Dict, len(o))
	for k, v := range o {
		if cp[k], err = DeepCopy(vm, v); err != nil {
			return
		}
	}
	return cp, nil
}

// IndexSet implements Object interface.
func (o Dict) IndexSet(_ *VM, index, value Object) error {
	o[index.ToString()] = value
	return nil
}

// IndexGet implements Object interface.
func (o Dict) IndexGet(_ *VM, index Object) (Object, error) {
	v, ok := o[index.ToString()]
	if ok {
		return v, nil
	}
	return Nil, nil
}

// Equal implements Object interface.
func (o Dict) Equal(right Object) bool {
	v, ok := right.(Dict)
	if !ok {
		return false
	}

	if len(o) != len(v) {
		return false
	}

	for k := range o {
		right, ok := v[k]
		if !ok {
			return false
		}
		if !o[k].Equal(right) {
			return false
		}
	}
	return true
}

// IsFalsy implements Object interface.
func (o Dict) IsFalsy() bool { return len(o) == 0 }

// Contains reports whether v is a key of the dict (`v in dict`).
// BinOpIn implements the `in` operator (ObjectWithInBinOperator): reports
// whether v is a key of o.
func (o Dict) BinOpIn(_ *VM, v Object) (Object, error) {
	_, ok := o[v.ToString()]
	return Bool(ok), nil
}

// BinOpAdd puts right's entries into the dict (ObjectWithAddBinOperator).
//
// A single keyValue sets that one entry — `d += keyValue(k, v)` — the way
// `arr += v` appends one element. Anything else is read as a sequence of
// entries and merged, which is what a dict, a keyValueArray or any iterable
// is. Use `++` when the operand must be a sequence.
func (o Dict) BinOpAdd(vm *VM, right Object) (Object, error) {
	if right == Nil {
		return nil, NewOperandTypeError(token.Add.String(), o.Type().Name(), right.Type().Name())
	}
	if kv, ok := right.(*KeyValue); ok {
		o[kv.K.ToString()] = kv.V
		return o, nil
	}
	err := IterateObject(vm, right, &NamedArgs{}, nil, func(e *KeyValue) error {
		o[e.K.ToString()] = e.V
		return nil
	})
	return o, err
}

// BinOpInc handles `dict ++ v` (ObjectWithIncBinOperator): v is a sequence of
// entries and they are merged in. Unlike `+`, which takes a single keyValue as
// one entry, `++` always spreads — so a keyValue reaches it as the two-element
// sequence it is, and `d ++ keyValue(k, v)` is a mistake this reports.
func (o Dict) BinOpInc(vm *VM, right Object) (Object, error) {
	if right == Nil {
		return nil, NewOperandTypeError(token.Inc.String(), o.Type().Name(), right.Type().Name())
	}
	err := IterateObject(vm, right, &NamedArgs{}, nil, func(e *KeyValue) error {
		o[e.K.ToString()] = e.V
		return nil
	})
	return o, err
}

// BinOpSub removes the keys in right from the dict (ObjectWithSubBinOperator).
func (o Dict) BinOpSub(vm *VM, right Object) (Object, error) {
	switch t := right.(type) {
	case Array:
		for _, key := range t {
			delete(o, key.ToString())
		}
		return o, nil
	case Dict:
		for key := range t {
			delete(o, key)
		}
		return o, nil
	case Str:
		delete(o, string(t))
		return o, nil
	case KeyValueArray:
		t = t.Normalized() // its resets applied (one built in Go may hold them)
		for _, kv := range t {
			delete(o, kv.K.ToString())
		}
		return o, nil
	default:
		if right != Nil && Iterable(vm, right) {
			err := IterateObject(vm, right, &NamedArgs{}, nil, func(e *KeyValue) error {
				delete(o, e.K.ToString())
				return nil
			})
			return o, err
		}
	}
	return nil, NewOperandTypeError(token.Sub.String(), o.Type().Name(), right.Type().Name())
}

// A dict orders after nil and is otherwise not comparable.
func (o Dict) BinOpLess(_ *VM, right Object) (Object, error) {
	return binCmpAfterNil(token.Less, o, right)
}

func (o Dict) BinOpLessEq(_ *VM, right Object) (Object, error) {
	return binCmpAfterNil(token.LessEq, o, right)
}

func (o Dict) BinOpGreater(_ *VM, right Object) (Object, error) {
	return binCmpAfterNil(token.Greater, o, right)
}

func (o Dict) BinOpGreaterEq(_ *VM, right Object) (Object, error) {
	return binCmpAfterNil(token.GreaterEq, o, right)
}

// IndexDelete tries to delete the string value of key from the map.
// IndexDelete implements IndexDeleter interface.
func (o Dict) IndexDelete(_ *VM, key Object) error {
	delete(o, key.ToString())
	return nil
}

// Length implements LengthGetter interface.
func (o Dict) Length() int {
	return len(o)
}

func (o Dict) ToKeyValueArray() (arr KeyValueArray) {
	for k, v := range o {
		arr = append(arr, &KeyValue{Str(k), v})
	}
	return
}

func (o Dict) Items(_ *VM, cb ItemsGetterCallback) (err error) {
	var i int
	for k, v := range o {
		if err = cb(i, &KeyValue{Str(k), v}); err != nil {
			return
		}
		i++
	}
	return
}

func (o Dict) Keys() Array {
	var (
		arr = make(Array, len(o))
		i   int
	)
	for key := range o {
		arr[i] = Str(key)
		i++
	}
	return arr
}

func (o Dict) SortedKeys() Array {
	keys := o.Keys()
	keys.Sort(nil, nil)
	return keys
}

func (o Dict) Values() Array {
	var (
		arr = make(Array, len(o))
		i   int
	)
	for _, value := range o {
		arr[i] = value
		i++
	}
	return arr
}

func (o Dict) Set(key string, value Object) {
	o[key] = value
}

func (o Dict) ToNamedArgs() *NamedArgs {
	if o == nil {
		o = make(Dict, len(o))
	}

	items := o.ToKeyValueArray()

	return &NamedArgs{
		m:       o,
		ready:   Dict{},
		sources: KeyValueArrays{items},
	}
}

// Get gets object by key. Return then if exists or Nil.
func (o Dict) Get(key string) (r Object) {
	r = o[key]
	if r == nil {
		r = Nil
	}
	return
}

// Backup returns a handle function to restores key value.
func (o Dict) Backup(key string) func() {
	v := o[key]
	if v != nil {
		return func() {
			o[key] = v
		}
	} else {
		return func() {
			delete(o, key)
		}
	}
}

func (o Dict) ToDict() Dict {
	return o
}

func (o Dict) UpdateIndexSetter(out StringIndexSetter) {
	for k, v := range o {
		out.Set(k, v)
	}
}

// SyncDict represents map of objects and implements Object interface.
type SyncDict struct {
	mu    sync.RWMutex
	Value Dict
}

var (
	_ Object       = (*SyncDict)(nil)
	_ Copier       = (*SyncDict)(nil)
	_ IndexDeleter = (*SyncDict)(nil)
	_ LengthGetter = (*SyncDict)(nil)
	_ KeysGetter   = (*SyncDict)(nil)
	_ ValuesGetter = (*SyncDict)(nil)
	_ ItemsGetter  = (*SyncDict)(nil)
)

// RLock locks the underlying mutex for reading.
func (o *SyncDict) RLock() {
	o.mu.RLock()
}

// RUnlock unlocks the underlying mutex for reading.
func (o *SyncDict) RUnlock() {
	o.mu.RUnlock()
}

// Lock locks the underlying mutex for writing.
func (o *SyncDict) Lock() {
	o.mu.Lock()
}

// Unlock unlocks the underlying mutex for writing.
func (o *SyncDict) Unlock() {
	o.mu.Unlock()
}

func (o *SyncDict) Type() ObjectType {
	return TSyncDict
}

func (o *SyncDict) ToString() string {
	o.mu.RLock()
	defer o.mu.RUnlock()

	return o.Value.ToString()
}

// Print writes the dict: its text `{a: 1}`; its literal, the constructor's
// call `syncDict({a: 1})` (gad code); its repr `‹syncDict: {a: ‹int: 1›}›`.
func (o *SyncDict) Print(state *PrinterState) error {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if state.IsRepr {
		return o.Value.PrintObject(state, o)
	}
	if state.IsLiteral() {
		state.WriteString("syncDict(")
		if err := o.Value.Print(state); err != nil {
			return err
		}
		return state.WriteString(")")
	}
	return o.Value.Print(state)
}

func (o *SyncDict) Format(f fmt.State, verb rune) {
	switch verb {
	case 'v':
		if f.Flag('#') {
			f.Write([]byte("&" + reflect.TypeOf(o).Elem().String()))
		}
		o.Value.Format(f, verb)
	}
}

// Copy implements Copier interface.
func (o *SyncDict) Copy() Object {
	o.mu.RLock()
	defer o.mu.RUnlock()

	return &SyncDict{
		Value: o.Value.Copy().(Dict),
	}
}

// DeepCopy implements DeepCopier interface.
func (o *SyncDict) DeepCopy(vm *VM) (v Object, err error) {
	o.mu.RLock()
	defer o.mu.RUnlock()

	if v, err = o.Value.DeepCopy(vm); err != nil {
		return
	}

	return &SyncDict{
		Value: v.(Dict),
	}, nil
}

// IndexSet implements Object interface.
func (o *SyncDict) IndexSet(vm *VM, index, value Object) error {
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.Value == nil {
		o.Value = Dict{}
	}
	return o.Value.IndexSet(vm, index, value)
}

// IndexGet implements Object interface.
func (o *SyncDict) IndexGet(vm *VM, index Object) (Object, error) {
	o.mu.RLock()
	defer o.mu.RUnlock()

	return o.Value.IndexGet(vm, index)
}

// Contains reports whether v is a key of the dict (`v in syncDict`).
// BinOpIn implements the `in` operator (ObjectWithInBinOperator): reports
// whether v is a key of the guarded dict.
func (o *SyncDict) BinOpIn(vm *VM, v Object) (Object, error) {
	o.mu.RLock()
	defer o.mu.RUnlock()

	return o.Value.BinOpIn(vm, v)
}

// Equal implements Object interface.
func (o *SyncDict) Equal(right Object) bool {
	o.mu.RLock()
	defer o.mu.RUnlock()

	return o.Value.Equal(right)
}

// IsFalsy implements Object interface.
func (o *SyncDict) IsFalsy() bool {
	o.mu.RLock()
	defer o.mu.RUnlock()

	return o.Value.IsFalsy()
}

// Get returns Object in map if exists.
func (o *SyncDict) Get(index string) (value Object, exists bool) {
	o.mu.RLock()
	value, exists = o.Value[index]
	o.mu.RUnlock()
	return
}

// Length returns the number of items in the dict.
func (o *SyncDict) Length() int {
	o.mu.RLock()
	n := len(o.Value)
	o.mu.RUnlock()
	return n
}

// IndexDelete tries to delete the string value of key from the map.
func (o *SyncDict) IndexDelete(vm *VM, key Object) error {
	o.mu.Lock()
	defer o.mu.Unlock()

	return o.Value.IndexDelete(vm, key)
}

// The binary operators delegate to the guarded dict under a read lock,
// mirroring Dict's per-operator ObjectWith{Op}BinOperator implementations.
func (o *SyncDict) BinOpAdd(vm *VM, right Object) (Object, error) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.Value.BinOpAdd(vm, right)
}

func (o *SyncDict) BinOpSub(vm *VM, right Object) (Object, error) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.Value.BinOpSub(vm, right)
}

func (o *SyncDict) BinOpLess(vm *VM, right Object) (Object, error) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.Value.BinOpLess(vm, right)
}

func (o *SyncDict) BinOpLessEq(vm *VM, right Object) (Object, error) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.Value.BinOpLessEq(vm, right)
}

func (o *SyncDict) BinOpGreater(vm *VM, right Object) (Object, error) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.Value.BinOpGreater(vm, right)
}

func (o *SyncDict) BinOpGreaterEq(vm *VM, right Object) (Object, error) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.Value.BinOpGreaterEq(vm, right)
}

func (o *SyncDict) Items(vm *VM, cb ItemsGetterCallback) (err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.Value.Items(vm, cb)
}

func (o *SyncDict) Keys() Array {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.Value.Keys()
}

func (o *SyncDict) Values() Array {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.Value.Values()
}

type CallWrapper struct {
	Caller    CallerObject
	Args      Args
	NamedArgs KeyValueArray
}

func (i *CallWrapper) Name() string {
	return "wrap"
}

func NewCallWrapper(caller CallerObject, args Args, namedArgs KeyValueArray) *CallWrapper {
	return &CallWrapper{Caller: caller, Args: args, NamedArgs: namedArgs}
}

func (i *CallWrapper) Call(c Call) (Object, error) {
	args := append(i.Args, c.Args...)
	nargs := NamedArgs{sources: KeyValueArrays{i.NamedArgs}}
	if len(c.NamedArgs.sources) > 0 {
		nargs.Add(c.NamedArgs.UnreadPairs())
	}
	return i.Caller.Call(Call{VM: c.VM, Args: args, NamedArgs: nargs, SkipValidation: c.SkipValidation})
}

func (i *CallWrapper) Type() ObjectType {
	return TCallWrapper
}

func (i *CallWrapper) ToString() string {
	return i.Type().ToString() + "{" + i.Caller.ToString() + "}"
}

func (CallWrapper) IsFalsy() bool {
	return false
}

func (CallWrapper) Equal(Object) bool {
	return false
}

var (
	_ IndexGetter      = (*IndexGetProxy)(nil)
	_ Iterabler        = (*IndexGetProxy)(nil)
	_ CanIterabler     = (*IndexGetProxy)(nil)
	_ NameCallerObject = (*IndexGetProxy)(nil)
)

type IndexGetProxy struct {
	GetIndexFunc   func(vm *VM, index Object) (value Object, err error)
	ToStrFunc      func() string
	PrintFunc      func(s *PrinterState) error
	IterateFunc    func(vm *VM, na *NamedArgs) Iterator
	InterfaceValue any
	CallNameFunc   func(name string, c Call) (Object, error)
}

func (i *IndexGetProxy) Print(state *PrinterState) error {
	if i.PrintFunc == nil {
		_, err := state.Write([]byte(i.ToString()))
		return err
	} else {
		return i.PrintFunc(state)
	}
}

func (i *IndexGetProxy) CallName(name string, c Call) (Object, error) {
	if i.CallNameFunc == nil {
		return nil, ErrInvalidIndex.NewError(name)
	}
	return i.CallNameFunc(name, c)
}

func (i *IndexGetProxy) Iterate(vm *VM, na *NamedArgs) Iterator {
	return i.IterateFunc(vm, na)
}

func (i *IndexGetProxy) CanIterate() bool {
	return i.IterateFunc != nil
}

func (i *IndexGetProxy) Type() ObjectType {
	return TIndexGetProxy
}

func (i *IndexGetProxy) ToString() string {
	if i.ToStrFunc != nil {
		return i.ToStrFunc()
	}
	return ReprQuote("indexGetProxy")
}

func (i *IndexGetProxy) IsFalsy() bool {
	return false
}

func (i *IndexGetProxy) Equal(right Object) bool {
	if ri, _ := right.(*IndexGetProxy); ri != nil {
		return &ri == &i
	}
	return false
}

func (i IndexGetProxy) IndexGet(vm *VM, index Object) (value Object, err error) {
	return i.GetIndexFunc(vm, index)
}

func (i *IndexGetProxy) ToInterface() any {
	return i.InterfaceValue
}

type IndexSetProxy struct {
	Set func(vm *VM, key, value Object) error
}

func (s *IndexSetProxy) IndexSet(vm *VM, index, value Object) error {
	return s.Set(vm, index, value)
}

type IndexDelProxy struct {
	Del func(vm *VM, key Object) error
}

func (p *IndexDelProxy) IndexDelete(vm *VM, key Object) error {
	return p.Del(vm, key)
}

var (
	_ IndexSetter = (*IndexProxy)(nil)
)

type IndexProxy struct {
	IndexGetProxy
	IndexSetProxy
}

// BinOpAdd merges an iterable's entries via the proxied index setter; the
// comparison operators order the proxy after nil.
func (o *IndexProxy) BinOpAdd(vm *VM, right Object) (Object, error) {
	if right != Nil && Iterable(vm, right) {
		err := IterateObject(vm, right, &NamedArgs{}, nil, func(e *KeyValue) error {
			return o.Set(vm, e.K, e.V)
		})
		return o, err
	}
	return nil, NewOperandTypeError(token.Add.String(), o.Type().Name(), right.Type().Name())
}

func (o *IndexProxy) BinOpLess(_ *VM, right Object) (Object, error) {
	return binCmpAfterNil(token.Less, o, right)
}

func (o *IndexProxy) BinOpLessEq(_ *VM, right Object) (Object, error) {
	return binCmpAfterNil(token.LessEq, o, right)
}

func (o *IndexProxy) BinOpGreater(_ *VM, right Object) (Object, error) {
	return binCmpAfterNil(token.Greater, o, right)
}

func (o *IndexProxy) BinOpGreaterEq(_ *VM, right Object) (Object, error) {
	return binCmpAfterNil(token.GreaterEq, o, right)
}

var (
	_ Indexer                  = (*IndexDeleteProxy)(nil)
	_ ObjectWithSubBinOperator = (*IndexDeleteProxy)(nil)
)

type IndexDeleteProxy struct {
	IndexGetProxy
	IndexSetProxy
	IndexDelProxy
}

// BinaryOp implements Object interface.
// BinOpAdd merges an iterable via the proxied index setter.
func (o *IndexDeleteProxy) BinOpAdd(vm *VM, right Object) (Object, error) {
	if right != Nil && Iterable(vm, right) {
		err := IterateObject(vm, right, &NamedArgs{}, nil, func(e *KeyValue) error {
			return o.Set(vm, e.K, e.V)
		})
		return o, err
	}
	return nil, NewOperandTypeError(token.Add.String(), o.Type().Name(), right.Type().Name())
}

// BinOpSub deletes the keys in right via the proxied delete.
func (o *IndexDeleteProxy) BinOpSub(vm *VM, right Object) (_ Object, err error) {
	switch t := right.(type) {
	case Array:
		for _, key := range t {
			if err = o.Del(vm, key); err != nil {
				return
			}
		}
		return o, nil
	case Dict:
		for key := range t {
			if err = o.Del(vm, Str(key)); err != nil {
				return
			}
		}
		return o, nil
	case KeyValueArray:
		t = t.Normalized() // its resets applied (one built in Go may hold them)
		for _, kv := range t {
			if err = o.Del(vm, kv.K); err != nil {
				return
			}
		}
		return o, nil
	default:
		if right != Nil && Iterable(vm, right) {
			err = IterateObject(vm, right, &NamedArgs{}, nil, func(e *KeyValue) error {
				return o.Del(vm, e.K)
			})
			return o, err
		}
	}
	return nil, NewOperandTypeError(token.Sub.String(), o.Type().Name(), right.Type().Name())
}

func (o *IndexDeleteProxy) BinOpLess(_ *VM, right Object) (Object, error) {
	return binCmpAfterNil(token.Less, o, right)
}

func (o *IndexDeleteProxy) BinOpLessEq(_ *VM, right Object) (Object, error) {
	return binCmpAfterNil(token.LessEq, o, right)
}

func (o *IndexDeleteProxy) BinOpGreater(_ *VM, right Object) (Object, error) {
	return binCmpAfterNil(token.Greater, o, right)
}

func (o *IndexDeleteProxy) BinOpGreaterEq(_ *VM, right Object) (Object, error) {
	return binCmpAfterNil(token.GreaterEq, o, right)
}

func StringIndexGetProxy(handler func(vm *VM, index string) (value Object, err error)) *IndexGetProxy {
	return &IndexGetProxy{
		GetIndexFunc: func(vm *VM, index Object) (value Object, err error) {
			if s, ok := index.(Str); !ok {
				return nil, ErrInvalidIndex
			} else {
				return handler(vm, string(s))
			}
		},
	}
}

var (
	_ Object      = (*MixedParams)(nil)
	_ IndexGetter = (*MixedParams)(nil)
)

type MixedParams struct {
	Positional Array
	Named      KeyValueArray
}

func (m *MixedParams) IndexGet(vm *VM, index Object) (value Object, err error) {
	switch t := index.(type) {
	case Str:
		switch t {
		case "positional":
			return m.Positional, nil
		case "named":
			return m.Named, nil
		}
		return Nil, ErrInvalidIndex.NewError(string(t))
	default:
		return m.Positional.IndexGet(vm, t)
	}
}

func (m *MixedParams) IsFalsy() bool {
	return m.Positional.IsFalsy() && m.Named.IsFalsy()
}

func (m *MixedParams) Type() ObjectType {
	return TMixedParams
}

func (m *MixedParams) ToDict() (d Dict) {
	d = Dict{}
	m.UpdateIndexSetter(d)
	return
}

func (m *MixedParams) UpdateIndexSetter(out StringIndexSetter) {
	out.Set("positional", m.Positional)
	out.Set("named", m.Named)
}

func (m *MixedParams) ToString() string {
	return m.ToDict().ToString()
}

func (m *MixedParams) Equal(right Object) bool {
	switch t := right.(type) {
	case *MixedParams:
		return m.Positional.Equal(t.Positional) && m.Named.Equal(t.Named)
	default:
		return false
	}
}

func (m *MixedParams) Print(state *PrinterState) error {
	return m.ToDict().Print(state)
}

var (
	_ Object         = (*TypedIdent)(nil)
	_ IndexGetSetter = (*TypedIdent)(nil)
	_ Printabler     = (*TypedIdent)(nil)
)

type TypedIdent struct {
	Name  string
	Types Array
	// TypesSymbols holds the parameter's type references as compile-time symbols
	// when a func-header value is compiled to a constant (see
	// compileFuncHeaderExpr). When set, the resolved Types are produced per-VM on
	// demand (resolveTypes) so the shared constant stays immutable and
	// thread-safe. Empty for TypedIdent values built at run time (the
	// `typedIdent`/`FunctionHeader` builtins), which carry resolved Types.
	TypesSymbols ParamType
	// Bound holds, by the index of TypesSymbols, what a symbol is bound to
	// where the header was written (ifaceTypesBinder): a variable's cell, a
	// structural type bound; nil, read in the current frame.
	Bound []Object
	// Self marks the `@self` type placeholder in an interface context-function
	// header: this param's type is the interface itself (see InterfaceContextFunc).
	Self bool
	// Nullable marks the ident as accepting nil in addition to its Types, written
	// `name? T` (`x? int`). It flows to a class field's nil acceptance.
	Nullable bool
}

// resolveTypes returns the ident's types, resolving TypesSymbols against vm when
// the ident was compiled to a constant. A fresh Array is returned so the shared
// constant is never mutated (mirrors ReturnVars.VMTypes).
func (t *TypedIdent) resolveTypes(vm *VM) (Array, error) {
	if len(t.TypesSymbols) == 0 || vm == nil {
		return t.Types, nil
	}
	out := make(Array, len(t.TypesSymbols))
	resolve := elemResolver(vm, t.TypesSymbols, t.Bound)
	for i, s := range t.TypesSymbols {
		v, err := resolve(s)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

// typeNames renders the ident's type names for display, from resolved Types when
// present, otherwise from the type symbols.
func (t *TypedIdent) typeNames() []string {
	if len(t.Types) > 0 {
		names := make([]string, len(t.Types))
		for i, o := range t.Types {
			if ot, ok := o.(ObjectType); ok {
				names[i] = ot.Name()
			} else {
				names[i] = o.ToString()
			}
		}
		return names
	}
	names := make([]string, len(t.TypesSymbols))
	for i, s := range t.TypesSymbols {
		names[i] = s.Name
	}
	return names
}

func (t *TypedIdent) IndexSet(_ *VM, index, value Object) (err error) {
	name := index.ToString()
	switch name {
	case "name":
		if s, ok := value.(Str); ok {
			t.Name = string(s)
		} else {
			err = ErrType
		}
	case "types":
		if arr, ok := value.(Array); ok {
			for i, o := range arr {
				if !IsType(o) {
					err = ErrType.NewErrorf("type[%d]: isn't type", i)
					return
				}
			}
			t.Types = arr
		} else {
			err = ErrType
		}
	default:
		err = ErrInvalidIndex.NewError(name)
	}
	return
}

func (t *TypedIdent) IndexGet(vm *VM, index Object) (value Object, err error) {
	name := index.ToString()
	switch name {
	case "name":
		value = Str(t.Name)
	case "types":
		value, err = t.resolveTypes(vm)
	default:
		err = ErrInvalidIndex.NewError(name)
	}
	return
}

func (t *TypedIdent) IsFalsy() bool {
	return len(t.Name) == 0
}

func (t *TypedIdent) Type() ObjectType {
	return TTypedIdent
}

func (t *TypedIdent) ToString() string {
	types := t.Types
	if len(types) == 0 && len(t.TypesSymbols) > 0 {
		names := t.typeNames()
		types = make(Array, len(names))
		for i, n := range names {
			types[i] = Str(n)
		}
	}
	return ReprQuote("typedIdent " + t.Name + " " + types.ToString())
}

func (t *TypedIdent) Equal(right Object) bool {
	r, _ := right.(*TypedIdent)
	if r == nil {
		return false
	}
	if r == t {
		return true
	}
	if t.Name != r.Name {
		return false
	}
	if len(t.TypesSymbols) > 0 || len(r.TypesSymbols) > 0 {
		if len(t.TypesSymbols) != len(r.TypesSymbols) {
			return false
		}
		for i := range t.TypesSymbols {
			if t.TypesSymbols[i].Name != r.TypesSymbols[i].Name {
				return false
			}
		}
		return true
	}
	return t.Types.Equal(r.Types)
}

func (t *TypedIdent) Print(state *PrinterState) error {
	return Dict{"name": Str(t.Name), "types": t.Types}.PrintObject(state, t)
}

var (
	_ Object       = (*ComputedValue)(nil)
	_ CallerObject = (*ComputedValue)(nil)
)

type ComputedValue struct {
	CallerObject CallerObject
}

func (v *ComputedValue) Call(c Call) (Object, error) {
	return v.CallerObject.Call(c)
}

func (v *ComputedValue) Name() string {
	return "computed value " + repr.Quote(v.CallerObject.Name())
}

func (v *ComputedValue) IsFalsy() bool {
	return false
}

func (v *ComputedValue) ToString() string {
	return v.String()
}

func (v *ComputedValue) Equal(right Object) bool {
	if r, _ := right.(*ComputedValue); r != nil {
		return r == v || r.CallerObject.Equal(v.CallerObject)
	}
	return false
}

func (ComputedValue) Type() ObjectType {
	return TComputedValue
}

func (v *ComputedValue) String() string {
	return string(MustToStr(nil, v))
}

func (v *ComputedValue) ReprTypeName() string {
	return "computed value"
}

func (v *ComputedValue) Print(state *PrinterState) error {
	return state.WithRepr(func(s *PrinterState) error {
		defer state.WrapRepr(v)()
		return s.Print(v.CallerObject)
	})
}
