// Copyright (c) 2020-2023 Ozan Hacıbekiroğlu.
// Use of this source code is governed by a MIT License
// that can be found in the LICENSE file.

// Copyright (c) 2019 Daniel Kang.
// Use of this source code is governed by a MIT License
// that can be found in the LICENSE.tengo file.

// Copyright 2009 The ToInterface Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.golang file.

package node

import (
	"bytes"
	"sort"
	"strings"

	"github.com/gad-lang/gad/parser/ast"
	"github.com/gad-lang/gad/parser/source"
	"github.com/gad-lang/gad/repr"
	"github.com/gad-lang/gad/token"
)

// BadExpr represents a bad expression.
type BadExpr struct {
	From source.Pos
	To   source.Pos
}

func (e *BadExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *BadExpr) Pos() source.Pos {
	return e.From
}

// End returns the position of first character immediately after the node.
func (e *BadExpr) End() source.Pos {
	return e.To
}

func (e *BadExpr) String() string {
	return repr.Quote("bad expression")
}

func (e *BadExpr) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteString(e.String())
}

// BinaryExpr represents a binary operator expression.
type BinaryExpr struct {
	LHS      Expr
	RHS      Expr
	Token    token.Token
	TokenPos source.Pos
}

func (e *BinaryExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *BinaryExpr) Pos() source.Pos {
	return e.LHS.Pos()
}

// End returns the position of first character immediately after the node.
func (e *BinaryExpr) End() source.Pos {
	return e.RHS.End()
}

func (e *BinaryExpr) String() string {
	// the assign-to-type operator formats tightly and without wrapping parens:
	// `a :: B` -> `a::B` (it binds tighter than the other binary operators).
	if e.Token == token.DoubleColon {
		return e.LHS.String() + e.Token.String() + e.RHS.String()
	}
	// the transforming casts `:>`/`::>` bind as tightly, spaced
	if isSpacedCast(e.Token) {
		return e.LHS.String() + " " + e.Token.String() + " " + e.RHS.String()
	}
	return "(" + e.LHS.String() + " " + e.Token.String() +
		" " + e.RHS.String() + ")"
}

func (e *BinaryExpr) WriteCode(ctx *CodeWriteContext) {
	e.WriteCodeWithParen(ctx, true)
}

func (e *BinaryExpr) WriteCodeWithParen(ctx *CodeWriteContext, paren bool) {
	// the assign-to-type operator formats tightly and without wrapping parens:
	// `a :: B` -> `a::B` (it binds tighter than the other binary operators).
	if e.Token == token.DoubleColon {
		e.LHS.WriteCode(ctx)
		ctx.WriteString(e.Token.String())
		e.RHS.WriteCode(ctx)
		return
	}
	// the transforming casts `:>`/`::>` bind as tightly as `::`: no wrapping
	// parens, but spaced
	if isSpacedCast(e.Token) {
		e.LHS.WriteCode(ctx)
		ctx.WriteString(" " + e.Token.String() + " ")
		e.RHS.WriteCode(ctx)
		return
	}
	if ctx.MinimalParens {
		prec := e.Token.Precedence()
		writeOperand(ctx, e.LHS, prec, false)
		ctx.WriteString(" " + e.Token.String() + " ")
		writeOperand(ctx, e.RHS, prec, true)
		return
	}
	if paren {
		ctx.WriteSingleByte('(')
	}
	e.LHS.WriteCode(ctx)
	ctx.WriteString(" " + e.Token.String() + " ")
	e.RHS.WriteCode(ctx)
	if paren {
		ctx.WriteSingleByte(')')
	}
}

// BroadcastExpr is `a .op b`: op applied item by item, an array of the
// results (Julia's broadcast). Its call form, `a.op(b; options)` — a `(`
// right after the operator —, is postfix (as a call) and passes its named
// arguments to the operator's handler (`nested`); without them it is
// `a .op b`.
type BroadcastExpr struct {
	LHS      Expr
	RHS      Expr
	Token    token.Token // the operator
	TokenPos source.Pos  // the `.`
	// Args of the call form `a.op(b; …)`: its one positional is RHS; nil
	// for `a .op b`.
	Args *CallArgs
}

func (e *BroadcastExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *BroadcastExpr) Pos() source.Pos {
	return e.LHS.Pos()
}

// End returns the position of first character immediately after the node.
func (e *BroadcastExpr) End() source.Pos {
	if e.Args != nil {
		return e.Args.RParen + 1
	}
	return e.RHS.End()
}

func (e *BroadcastExpr) String() string {
	if e.Args != nil {
		return e.LHS.String() + "." + e.Token.String() + e.Args.String()
	}
	return "(" + e.LHS.String() + " ." + e.Token.String() + " " + e.RHS.String() + ")"
}

func (e *BroadcastExpr) WriteCode(ctx *CodeWriteContext) {
	if e.Args != nil {
		if exprPrecedence(e.LHS) != 0 {
			ctx.WriteSingleByte('(')
			e.LHS.WriteCode(ctx)
			ctx.WriteSingleByte(')')
		} else {
			e.LHS.WriteCode(ctx)
		}
		ctx.WriteString("." + e.Token.String())
		e.Args.WriteCode(ctx)
		return
	}
	if ctx.MinimalParens {
		prec := e.Token.Precedence()
		writeOperand(ctx, e.LHS, prec, false)
		ctx.WriteString(" ." + e.Token.String() + " ")
		writeOperand(ctx, e.RHS, prec, true)
		return
	}
	ctx.WriteSingleByte('(')
	e.LHS.WriteCode(ctx)
	ctx.WriteString(" ." + e.Token.String() + " ")
	e.RHS.WriteCode(ctx)
	ctx.WriteSingleByte(')')
}

// exprPrecedence is how tightly x binds as an operand, written with minimal
// parentheses: a binary its operator's, a conditional the loosest of all, a
// `x == nil` unary a comparison's; anything else binds tighter than any
// operator (0 when it needs none).
func exprPrecedence(x Expr) int {
	switch t := x.(type) {
	case *BinaryExpr:
		return t.Token.Precedence()
	case *BroadcastExpr:
		if t.Args == nil {
			return t.Token.Precedence()
		}
	case *CondExpr:
		return 1
	case *UnaryExpr:
		if t.Token == token.Null || t.Token == token.NotNull {
			return token.Equal.Precedence()
		}
	}
	return 0
}

// writeOperand writes x, an operand of an operator of precedence prec, in
// parentheses only when it would not group as it is without them: a looser
// operand, or one as loose on the right (the operators group to the left).
// From the source this never happens — its parentheses are ParenExprs —; it
// keeps a tree made by code right.
func writeOperand(ctx *CodeWriteContext, x Expr, prec int, rhs bool) {
	p := exprPrecedence(x)
	if p != 0 && (p < prec || p == prec && rhs) {
		ctx.WriteSingleByte('(')
		x.WriteCode(ctx)
		ctx.WriteSingleByte(')')
		return
	}
	x.WriteCode(ctx)
}

// colonBaseNeedsParen reports whether x renders as a bare `::` expression (a
// DoubleColon BinaryExpr, possibly inside redundant parens). Such an operand
// must be parenthesised when it is the base of a tighter postfix operation
// (selector, index, call, slice), since `.`/`[]`/`()` bind tighter than `::` —
// otherwise `(x::T).m` would round-trip to `x::T.m` == `x::(T.m)`.
func colonBaseNeedsParen(x Expr) bool {
	switch t := x.(type) {
	case *ParenExpr:
		return colonBaseNeedsParen(t.Expr)
	case *BinaryExpr:
		return t.Token == token.DoubleColon || isSpacedCast(t.Token)
	}
	return false
}

// isSpacedCast reports whether tok is a transforming cast, `:>` or `::>`:
// written spaced, but as unparenthesised as `::`.
func isSpacedCast(tok token.Token) bool {
	return tok == token.ColonGreater || tok == token.DoubleColonGreater
}

// writeColonBase writes the base of a postfix expression, wrapping a bare `::`
// operand in parens so the postfix operator does not bind into its right side.
func writeColonBase(ctx *CodeWriteContext, x Expr) {
	if colonBaseNeedsParen(x) {
		ctx.WriteSingleByte('(')
		x.WriteCode(ctx)
		ctx.WriteSingleByte(')')
	} else {
		x.WriteCode(ctx)
	}
}

// parenColonBase is the String() counterpart of writeColonBase.
func parenColonBase(x Expr) string {
	if colonBaseNeedsParen(x) {
		return "(" + x.String() + ")"
	}
	return x.String()
}

type BoolExpr interface {
	Expr
	Bool() bool
}

// CallExpr represents a function call expression.
type CallExpr struct {
	Func Expr
	CallArgs
}

func (e *CallExpr) GetCallArgs() *CallArgs {
	return &e.CallArgs
}

func (e *CallExpr) ExprNode() {}

// CallPos returns the position of the fist valid call pos
func (e *CallExpr) CallPos() source.Pos {
	if e.CallArgs.LParen.IsValid() {
		return e.CallArgs.LParen
	}
	return e.Func.Pos()
}

// Pos returns the position of first character belonging to the node.
func (e *CallExpr) Pos() source.Pos {
	return e.Func.Pos()
}

// End returns the position of first character immediately after the node.
func (e *CallExpr) End() source.Pos {
	return e.RParen + 1
}

func (e *CallExpr) String() string {
	var s string
	if f, _ := e.Func.(*FuncExpr); f != nil {
		s = EParen(f, 0, 0).String()
	} else {
		s = parenColonBase(e.Func)
	}
	var buf = bytes.NewBufferString(s)
	e.CallArgs.StringW(buf)
	return buf.String()
}

func (e *CallExpr) WriteCode(ctx *CodeWriteContext) {
	if f, _ := e.Func.(*FuncExpr); f != nil {
		(EParen(f, 0, 0)).WriteCode(ctx)
	} else {
		writeColonBase(ctx, e.Func)
	}
	e.CallArgs.WriteCode(ctx)
}

func WithCallArgs[T interface{ GetCallArgs() *CallArgs }](e T, do func(args *CallArgs)) T {
	do(e.GetCallArgs())
	return e
}

// NullishCallExpr represents an optional (nullish) call `x?.(args)`: x is
// evaluated once and called only when it is not nil; otherwise the whole
// expression evaluates to nil. It is the call counterpart of the `?.` nullish
// selector and is shorthand for `x != nil ? x(args) : nil`.
type NullishCallExpr struct {
	Func Expr
	CallArgs
}

func (e *NullishCallExpr) GetCallArgs() *CallArgs { return &e.CallArgs }

func (e *NullishCallExpr) ExprNode() {}

// CallPos returns the position of the first valid call pos.
func (e *NullishCallExpr) CallPos() source.Pos {
	if e.CallArgs.LParen.IsValid() {
		return e.CallArgs.LParen
	}
	return e.Func.Pos()
}

// Pos returns the position of first character belonging to the node.
func (e *NullishCallExpr) Pos() source.Pos {
	return e.Func.Pos()
}

// End returns the position of first character immediately after the node.
func (e *NullishCallExpr) End() source.Pos {
	return e.RParen + 1
}

func (e *NullishCallExpr) String() string {
	var buf = bytes.NewBufferString(parenColonBase(e.Func))
	buf.WriteString("?.")
	e.CallArgs.StringW(buf)
	return buf.String()
}

func (e *NullishCallExpr) WriteCode(ctx *CodeWriteContext) {
	writeColonBase(ctx, e.Func)
	ctx.WriteString("?.")
	e.CallArgs.WriteCode(ctx)
}

// CondExpr represents a ternary conditional expression.
type CondExpr struct {
	Cond        Expr
	True        Expr
	False       Expr
	QuestionPos source.Pos
	ColonPos    source.Pos
}

func (e *CondExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *CondExpr) Pos() source.Pos {
	return e.Cond.Pos()
}

// End returns the position of first character immediately after the node.
func (e *CondExpr) End() source.Pos {
	return e.False.End()
}

func (e *CondExpr) String() string {
	return "(" + e.Cond.String() + " ? " + e.True.String() +
		" : " + e.False.String() + ")"
}

func (e *CondExpr) WriteCode(ctx *CodeWriteContext) {
	if ctx.MinimalParens {
		// the condition groups tighter than a conditional; the branches
		// take one as they are (`a ? b : c ? d : e`)
		writeOperand(ctx, e.Cond, 2, false)
		ctx.WriteString(" ? ")
		e.True.WriteCode(ctx)
		ctx.WriteString(" : ")
		e.False.WriteCode(ctx)
		return
	}
	ctx.WriteSingleByte('(')
	e.Cond.WriteCode(ctx)
	ctx.WriteString(" ? ")
	e.True.WriteCode(ctx)
	ctx.WriteString(" : ")
	e.False.WriteCode(ctx)
	ctx.WriteSingleByte(')')
}

// WithExpr is the expression form `with Resource [as IDENT]: Value`: it enters
// the resource (gad.enter), evaluates Value, exits (gad.exit) and yields Value.
//
// The block form `with Resource [as IDENT] { Body }` is also an expression: it
// enters the resource, runs Body (with IDENT bound to the resource), exits, and
// yields the resource itself. In that form Body is non-nil and Value is nil.
type WithExpr struct {
	WithPos  source.Pos
	Resource Expr
	Ident    *IdentExpr // `as IDENT`, or nil
	ColonPos source.Pos
	Value    Expr       // colon form; nil for the block form
	Body     *BlockStmt // block form; nil for the colon form
}

func (e *WithExpr) ExprNode() {}

func (e *WithExpr) Pos() source.Pos { return e.WithPos }

func (e *WithExpr) End() source.Pos {
	if e.Body != nil {
		return e.Body.End()
	}
	return e.Value.End()
}

func (e *WithExpr) head() string {
	if e.Ident != nil {
		return e.Resource.String() + " as " + e.Ident.String()
	}
	return e.Resource.String()
}

func (e *WithExpr) String() string {
	if e.Body != nil {
		return "(with " + e.head() + " " + e.Body.String() + ")"
	}
	return "(with " + e.head() + ": " + e.Value.String() + ")"
}

func (e *WithExpr) WriteCode(ctx *CodeWriteContext) {
	if e.Body != nil {
		ctx.WriteString("with " + e.head() + " ")
		e.Body.WriteCode(ctx)
		return
	}
	ctx.WriteString("with " + e.head() + ": ")
	e.Value.WriteCode(ctx)
}

// IdentExpr represents an identifier.
type IdentExpr struct {
	Name    string
	NamePos source.Pos
	Empty   bool
}

func (e *IdentExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *IdentExpr) Pos() source.Pos {
	return e.NamePos
}

// End returns the position of first character immediately after the node.
func (e *IdentExpr) End() source.Pos {
	return source.Pos(int(e.NamePos) + len(e.Name))
}

func (e *IdentExpr) String() string {
	if e != nil {
		return e.Name
	}
	return nullRep
}

func (e *IdentExpr) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteString(e.Name)
}

type TypeExpr struct {
	Expr
}

func (e *TypeExpr) ExprNode() {}

func (e *TypeExpr) Pos() source.Pos {
	return e.Expr.Pos()
}

func (e *TypeExpr) End() source.Pos {
	return e.Expr.End()
}

func (e *TypeExpr) Ident() *IdentExpr {
	var walk func(e Expr) *IdentExpr
	walk = func(e Expr) *IdentExpr {
		switch e := e.(type) {
		case *IdentExpr:
			return e
		case *IndexExpr:
			return walk(e.X)
		case *SelectorExpr:
			return walk(e.X)
		}
		return nil
	}
	return walk(e.Expr)
}

// TypeUnionExpr is a first-class type-union value written `type T1|T2|…`
// (e.g. `type int|uint`). It evaluates to a TypeUnion at run time; a value
// satisfies it when it satisfies any member. Members are the same type forms a
// parameter type accepts: named types, interfaces, method interfaces and
// func-header types.
type TypeUnionExpr struct {
	TypePos source.Pos  // position of the `type` keyword
	Types   []*TypeExpr // the union members (at least one)
	// Decl marks the union of a declaration — `type Name <T1|T2>` —, written
	// back so; Meta is its `[k=v, …]` metadata, read as `Name.@meta`.
	Decl bool
	Meta *KeyValueArrayLit
}

func (e *TypeUnionExpr) ExprNode() {}

func (e *TypeUnionExpr) Pos() source.Pos { return e.TypePos }

func (e *TypeUnionExpr) End() source.Pos {
	if n := len(e.Types); n > 0 {
		return e.Types[n-1].End()
	}
	return e.TypePos
}

func (e *TypeUnionExpr) String() string {
	parts := make([]string, len(e.Types))
	for i, t := range e.Types {
		parts[i] = t.String()
	}
	return "type <" + strings.Join(parts, "|") + ">"
}

func (e *TypeUnionExpr) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteString(e.String())
}

// MetaTypeExpr is a `type<X>` (or `type<X|Y|…>`) meta-type written in a
// parameter-type position: it matches the TYPE VALUE X (a class or other object
// type) rather than an instance of X; a union `type<X|Y>` matches the type value X
// or Y. It lowers to one MetaType per target. (At an expression position `type <…>`
// is a TypeUnion instead; the meta form lives only where a parameter type is
// parsed.)
type MetaTypeExpr struct {
	TypePos source.Pos  // position of the `type` keyword
	Targets []*TypeExpr // the target types (one, or several for a union)
	Gt      source.Pos  // position of the closing `>`
}

func (e *MetaTypeExpr) ExprNode() {}

func (e *MetaTypeExpr) Pos() source.Pos { return e.TypePos }

func (e *MetaTypeExpr) End() source.Pos { return e.Gt + 1 }

func (e *MetaTypeExpr) String() string {
	parts := make([]string, len(e.Targets))
	for i, t := range e.Targets {
		parts[i] = t.String()
	}
	return "type<" + strings.Join(parts, "|") + ">"
}

func (e *MetaTypeExpr) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteString(e.String())
}

type TypedIdentExpr struct {
	Ident *IdentExpr
	Type  []*TypeExpr
	// Nullable marks the identifier as accepting nil in addition to its declared
	// types, written with a `?` after the name (`x? int`, `x? int|str`), or after
	// the type of an unnamed return (`<int|str?>`).
	Nullable bool
}

func (e *TypedIdentExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *TypedIdentExpr) Pos() source.Pos {
	if e.Ident != nil {
		return e.Ident.Pos()
	}
	if len(e.Type) > 0 {
		return e.Type[0].Pos()
	}
	return source.NoPos
}

// End returns the position of first character immediately after the node.
func (e *TypedIdentExpr) End() source.Pos {
	if len(e.Type) > 0 {
		return e.Type[len(e.Type)-1].End()
	}
	if e.Ident != nil {
		return e.Ident.End()
	}
	return source.NoPos
}

func (e *TypedIdentExpr) String() string {
	if e != nil {
		name := e.Ident.String()
		if e.Nullable {
			name += "?"
		}
		l := len(e.Type)
		if l == 0 {
			return name
		}
		var s = make([]string, l)
		for i, t := range e.Type {
			s[i] = t.String()
		}
		types := strings.Join(s, "|")
		// An unnamed entry (an unnamed union return type, `<int|str>`) has no
		// leading name — render just the type union.
		if e.Ident.String() != "" {
			return name + " " + types
		}
		// … and a `?` after it when nil is returned too (`<int|str?>`)
		if e.Nullable {
			types += "?"
		}
		return types
	}
	return nullRep
}

// nameCode is the identifier as written, with a trailing `?` when nullable.
// Empty for an unnamed entry (e.g. an unnamed union return type `<int|str>`).
func (e *TypedIdentExpr) nameCode() string {
	name := e.Ident.String()
	if name != "" && e.Nullable {
		name += "?"
	}
	return name
}

func (e *TypedIdentExpr) WriteCode(ctx *CodeWriteContext) {
	if e == nil {
		ctx.WriteString(nullRep)
		return
	}
	if len(e.Type) == 0 {
		ctx.WriteString(e.nameCode())
		return
	}

	// A union is spelled with a space before each `|`. When it stays on one line
	// the `|` also has a trailing space (`int | bool`); when a multi-type union
	// overflows under NEW_LINE_CALC the types wrap greedily — packed onto the
	// line and continued on the next (extra-indented) line only when the next
	// type would overflow, with the `|` trailing the line and no space after it.
	wrap := false
	if len(e.Type) > 1 && ctx.Flags.Has(CodeWriteContextFlagFormatNewLineCalc) {
		width, multiline := ctx.measure(ctx.Column(), func() {
			e.writeInlineUnion(ctx)
		})
		wrap = multiline || width > ctx.maxColumns()
	}

	if !wrap {
		e.writeInlineUnion(ctx)
		return
	}

	if name := e.nameCode(); name != "" {
		ctx.WriteString(name, " ")
	}
	ctx.Depth++ // continuation lines indent one extra level
	ctx.WriteGreedy(len(e.Type), " | ", " |", func(i int) {
		ctx.WriteString(e.Type[i].String())
	})
	ctx.Depth--
}

// writeInlineUnion renders `ident T1 | T2 | ...` on a single line.
func (e *TypedIdentExpr) writeInlineUnion(ctx *CodeWriteContext) {
	// An unnamed entry (an unnamed union return type, `<int|str>`) has no leading
	// name — render just the union.
	if name := e.nameCode(); name != "" {
		ctx.WriteString(name, " ")
	}
	for i, t := range e.Type {
		if i > 0 {
			ctx.WriteString(" | ")
		}
		// an anonymous class (`a class { … }`) is a body, laid out as one: in
		// the writer's context, a field per line
		if lit, ok := t.Expr.(*TypeLitExpr); ok {
			lit.WriteCode(ctx)
			continue
		}
		if ctx.MinimalParens {
			// the source's parentheses: `Range[int|float]` is a union of
			// types; `Range[(int | float)]` an operation on two values
			t.Expr.WriteCode(ctx)
			continue
		}
		ctx.WriteString(t.String())
	}
	// an unnamed nullable return type: `<int | str?>`
	if e.Nullable && e.Ident.String() == "" {
		ctx.WriteString("?")
	}
}

// ImportExpr represents an import expression: `import("name"; params…)`.
//
// A module name holding a glob meta character (`*`, `?`, `[…]`; `**` spans
// directories) imports every module it matches and yields an array of them,
// sorted by path — `import("./plugins/*.gad")`. The named args `@includes`,
// `@excludes`, `@includes_re` and `@excludes_re` filter the matches like embed's
// filters (`@`-prefixed since the other named args are module params); `*_test`
// files are skipped unless an include naming `_test` selects them.
type ImportExpr struct {
	CallExpr
	// Directive marks an import written as the statement `@import "m"`
	// (`as name`, `{ … } from`): the formatter writes it back so.
	Directive bool
	// MainName marks `@import name from "m"`, the module's main as name
	// (ParseImportMain): its pattern `{main: name}` is not written.
	MainName bool
}

// importDirective is the `@import` of stmt — an ExprStmt or an AssignStmt
// lowered from one —, or nil.
func importDirective(stmt Stmt) *ImportExpr {
	var x Expr
	switch s := stmt.(type) {
	case *ExprStmt:
		x = s.Expr
	case *AssignStmt:
		if len(s.RHS) == 1 && len(s.LHS) == 1 && s.Token == token.Define {
			x = s.RHS[0]
		}
	}
	if imp, ok := x.(*ImportExpr); ok && imp.Directive {
		return imp
	}
	return nil
}

// writeImportDirective writes stmt — its import imp — as the `@import` it
// was written as.
func writeImportDirective(ctx *CodeWriteContext, stmt Stmt, imp *ImportExpr) {
	ctx.WriteString("@import ")
	name := imp.Args.Values[0]
	if a, ok := stmt.(*AssignStmt); ok {
		switch lhs := a.LHS[0].(type) {
		case *IdentExpr:
			name.WriteCode(ctx)
			ctx.WriteString(" as " + lhs.Name)
			return
		case *KeyValueArrayLit:
			if imp.MainName && len(lhs.Elements) == 1 {
				if kv, ok := lhs.Elements[0].(*KeyValuePairLit); ok {
					kv.Value.WriteCode(ctx)
					ctx.WriteString(" from ")
					name.WriteCode(ctx)
					return
				}
			}
			lhs.WriteCode(ctx)
			ctx.WriteString(" from ")
			name.WriteCode(ctx)
			return
		}
	}
	name.WriteCode(ctx)
}

func (e *ImportExpr) ModuleName() string {
	return e.Args.Values[0].(*StrLit).Value()
}

func (e *ImportExpr) ExprNode() {}

func (e *ImportExpr) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteString(e.String())
}

func (e *ImportExpr) Build() (moduleName string, args CallArgs) {
	moduleName = e.ModuleName()
	call := e.CallExpr
	call.Args.Values = call.Args.Values[1:]
	args = call.CallArgs
	return
}

// EmbedExpr represents an embed expression that embeds external files or directories
// into the compiled program at compile time. It resolves to an EmbeddedNodeFS at runtime.
//
// Syntax: embed(path [; namedParams...])
//
// The path must be a single string or symbol literal specifying the file or directory to embed.
//
// Named parameters (all optional):
//   - sources: array of string/symbol literals specifying source paths
//   - includes: array of string/symbol literals for file inclusion patterns
//   - excludes: array of string/symbol literals for file exclusion patterns
//   - includes_re: array of string/symbol literals for regex file inclusion patterns
//   - excludes_re: array of string/symbol literals for regex file exclusion patterns
//   - config_file: string/symbol literal pointing to a YAML config file with the above named params
//   - tree: flag (no value) to embed directory tree recursively
//
// Example:
//
//	embed("file.txt")
//	embed("dir"; tree)
//	embed("dir"; includes=["*.go"], excludes=["*_test.go"])
//	embed("dir"; sources=["a", "b"], tree)
//	embed("dir"; config_file="embed.yaml")
type EmbedExpr struct {
	Args     CallArgs
	Token    token.Token
	TokenPos source.Pos
}

func (e *EmbedExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *EmbedExpr) Pos() source.Pos {
	return e.TokenPos
}

// End returns the position of first character immediately after the node.
func (e *EmbedExpr) End() source.Pos {
	return e.Args.End()
}

func (e *EmbedExpr) String() string {
	return `embed` + e.Args.String()
}

// Path returns the file or directory path specified as the first argument to embed.
func (e *EmbedExpr) Path() (s string) {
	switch t := e.Args.Args.Values[0].(type) {
	case *StrLit:
		s = t.Value()
	case *SymbolLit:
		s = t.Value()
	}
	return
}

// Sources returns the list of source paths from the "sources" named parameter.
func (e *EmbedExpr) Sources() []string {
	return e.getStrings("sources")
}

// Includes returns the list of inclusion patterns from the "includes" named parameter.
func (e *EmbedExpr) Includes() []string {
	return e.getStrings("includes")
}

// Excludes returns the list of exclusion patterns from the "excludes" named parameter.
func (e *EmbedExpr) Excludes() []string {
	return e.getStrings("excludes")
}

// IncludesRe returns the list of regex inclusion patterns from the "includes_re" named parameter.
func (e *EmbedExpr) IncludesRe() []string {
	return e.getStrings("includes_re")
}

// ExcludesRe returns the list of regex exclusion patterns from the "excludes_re" named parameter.
func (e *EmbedExpr) ExcludesRe() []string {
	return e.getStrings("excludes_re")
}

func (e *EmbedExpr) getNvalue(nameArg string) (v Expr, ok bool) {
	for i, expr := range e.Args.NamedArgs.Names {
		if expr.Ident != nil && expr.Ident.Name == nameArg {
			ok = true
			v = e.Args.NamedArgs.Values[i]
			break
		}
	}
	return
}

func (e *EmbedExpr) getStrings(nameArg string) (s []string) {
	if v, _ := e.getNvalue(nameArg); v != nil {
		switch t := v.(type) {
		case *ArrayExpr:
			for _, av := range t.Elements {
				switch a := av.(type) {
				case *StrLit:
					s = append(s, a.Value())
				case *SymbolLit:
					s = append(s, a.Value())
				}
			}
		}
	}
	return
}

// ConfigFile returns the config file path from the "config_file" named parameter.
func (e *EmbedExpr) ConfigFile() string {
	if v, ok := e.getNvalue("config_file"); ok && v != nil {
		switch t := v.(type) {
		case *StrLit:
			return t.Value()
		case *SymbolLit:
			return t.Value()
		}
	}
	return ""
}

// Tree returns true if the "tree" flag is set, indicating recursive directory embedding.
func (e *EmbedExpr) Tree() bool {
	if v, ok := e.getNvalue("tree"); ok {
		return v == nil
	}
	return false
}

func (e *EmbedExpr) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteString("embed")
	e.Args.WriteCode(ctx)
}

// IndexExpr represents an index expression.
type IndexExpr struct {
	X      Expr
	LBrack source.Pos
	Index  Expr
	RBrack source.Pos
}

func (e *IndexExpr) GetX() Expr {
	return e.X
}

func (e *IndexExpr) GetY() Expr {
	return e.Index
}

func (e *IndexExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *IndexExpr) Pos() source.Pos {
	return e.X.Pos()
}

// End returns the position of first character immediately after the node.
func (e *IndexExpr) End() source.Pos {
	return e.RBrack + 1
}

func (e *IndexExpr) String() string {
	var index string
	if e.Index != nil {
		index = e.Index.String()
	}
	return parenColonBase(e.X) + "[" + index + "]"
}

func (e *IndexExpr) WriteCode(ctx *CodeWriteContext) {
	writeColonBase(ctx, e.X)
	ctx.WriteString("[")
	e.Index.WriteCode(ctx)
	ctx.WriteString("]")
}

// ParenExpr represents a parenthesis wrapped expression.
type ParenExpr struct {
	Expr   Expr
	LParen Token
	RParen Token
}

func (e *ParenExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *ParenExpr) Pos() source.Pos {
	return e.LParen.Pos
}

// End returns the position of first character immediately after the node.
func (e *ParenExpr) End() source.Pos {
	return e.RParen.Pos + 1
}

func (e *ParenExpr) String() string {
	var s string
	switch t := e.Expr.(type) {
	case *CondExpr, *UnaryExpr:
		// a conditional, a unary expression write their own parentheses:
		// `(c ? a : b)`, `(!x)` once
		if e.LParen.Token == token.LParen {
			return t.String()
		}
		s = t.String()
	case *ParenExpr:
		if e.LParen.Token == token.LParen {
			s = t.Expr.String()
		} else {
			s = t.String()
		}
	case *BinaryExpr:
		s = t.LHS.String() + " " + t.Token.String() + " " + t.RHS.String()
	default:
		s = t.String()
	}
	return e.LParen.Token.String() + s + e.RParen.Token.String()
}

func (e *ParenExpr) WriteCode(ctx *CodeWriteContext) {
	if ctx.ParenMarks {
		ctx.WriteString("⟨" + e.LParen.Token.String())
		e.Expr.WriteCode(ctx)
		ctx.WriteString(e.RParen.Token.String() + "⟩")
		return
	}
	if ctx.MinimalParens {
		// the parentheses of the source, once: what they hold does not wrap
		// itself
		if _, nested := e.Expr.(*ParenExpr); nested && e.LParen.Token == token.LParen {
			e.Expr.WriteCode(ctx)
			return
		}
		ctx.WriteString(e.LParen.Token.String())
		e.Expr.WriteCode(ctx)
		ctx.WriteString(e.RParen.Token.String())
		return
	}
	switch t := e.Expr.(type) {
	case *CondExpr:
		// a conditional writes its own parentheses: `(c ? a : b)` once
		if e.LParen.Token == token.LParen {
			t.WriteCode(ctx)
		} else {
			ctx.WriteString(e.LParen.Token.String())
			t.WriteCode(ctx)
			ctx.WriteString(e.RParen.Token.String())
		}
	case *ParenExpr:
		if e.LParen.Token == token.LParen {
			e.Expr.WriteCode(ctx)
		} else {
			ctx.WriteString(e.LParen.Token.String())
			t.WriteCode(ctx)
			ctx.WriteString(e.RParen.Token.String())
		}
	case *BinaryExpr:
		if e.LParen.Token == token.LParen {
			t.WriteCode(ctx)
		} else {
			ctx.WriteString(e.LParen.Token.String())
			ctx.WriteString(t.LHS.String() + " " + t.Token.String() + " " + t.RHS.String())
			ctx.WriteString(e.RParen.Token.String())
		}
	case *UnaryExpr:
		// A UnaryExpr already writes its own parentheses, so a normal `(` paren
		// around it delegates to the child instead of adding a second pair —
		// otherwise `(!x)` would grow to `((!x))` on every format pass.
		if e.LParen.Token == token.LParen {
			t.WriteCode(ctx)
		} else {
			ctx.WriteString(e.LParen.Token.String())
			t.WriteCode(ctx)
			ctx.WriteString(e.RParen.Token.String())
		}
	default:
		ctx.WriteString(e.LParen.Token.String())
		e.Expr.WriteCode(ctx)
		ctx.WriteString(e.RParen.Token.String())
	}
}

func (e *ParenExpr) ToMultiParenExpr() *MultiParenExpr {
	return &MultiParenExpr{
		PositionalElements: Exprs{e.Expr},
		LParen:             e.LParen,
		RParen:             e.RParen,
	}
}

func (e *ParenExpr) Items() Exprs {
	return Exprs{e.Expr}
}

// MultiParenExpr represents a parenthesis wrapped expressions.
type MultiParenExpr struct {
	LParen             Token
	RParen             Token
	PositionalElements Exprs
	NamedElements      Exprs
}

func (e *MultiParenExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *MultiParenExpr) Pos() source.Pos {
	return e.LParen.Pos
}

// End returns the position of first character immediately after the node.
func (e *MultiParenExpr) End() source.Pos {
	return e.RParen.Pos + 1
}

func (e *MultiParenExpr) String() string {
	var s strings.Builder
	s.WriteString(e.LParen.Token.String() + ",")

	if len(e.PositionalElements) > 0 {
		s.WriteString(" ")
	}

	for i, expr := range e.PositionalElements {
		if i > 0 {
			s.WriteString(", ")
		}
		s.WriteString(expr.String())
	}

	if len(e.NamedElements) > 0 {
		s.WriteString("; ")
		for i, expr := range e.NamedElements {
			if i > 0 {
				s.WriteString(", ")
			}
			s.WriteString(expr.String())
		}
	}
	s.WriteString(e.RParen.Token.String())
	return s.String()
}

func (e *MultiParenExpr) ToMultiParenExpr() *MultiParenExpr {
	return e
}

// WriteCode renders the canonical `(, positional; named )` form inline, mirroring
// String. It is intentionally inline: the previous multiline path was broken —
// it duplicated the positional items and wrote them again in place of the named
// items (using PositionalElements for both loops), dropping the named side.
func (e *MultiParenExpr) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteString(e.LParen.Token.String())
	ctx.WriteString(",")
	if len(e.PositionalElements) > 0 {
		ctx.WriteSingleByte(' ')
	}
	for i, expr := range e.PositionalElements {
		if i > 0 {
			ctx.WriteString(", ")
		}
		expr.WriteCode(ctx)
	}
	if len(e.NamedElements) > 0 {
		ctx.WriteString("; ")
		for i, expr := range e.NamedElements {
			if i > 0 {
				ctx.WriteString(", ")
			}
			expr.WriteCode(ctx)
		}
	}
	ctx.WriteString(e.RParen.Token.String())
}

// lastArgVarLit reports whether the last element of exprs is an *ArgVarLit
// (a trailing `*spread`), returning it when so.
func lastArgVarLit(exprs []Expr) (*ArgVarLit, bool) {
	if n := len(exprs); n > 0 {
		if v, ok := exprs[n-1].(*ArgVarLit); ok {
			return v, true
		}
	}
	return nil, false
}

func (e *MultiParenExpr) ToCallArgs(strict bool) (args *CallArgs, err *NodeError) {
	args = new(CallArgs)
	args.LParen = e.LParen.Pos
	args.RParen = e.RParen.Pos

	var n Expr

	// Positional args may interleave several spreads (`f(1, *a, 2, *b)`). A single
	// trailing spread keeps the compact `Var` form (unchanged bytecode); anything
	// else (a spread that is not last, or more than one) is kept inline in Values
	// in source order, and the compiler merges them into one array at the call
	// site. The func-header conversion validates that only a trailing spread is
	// used for parameter lists.
	pe := e.PositionalElements
	spreads := 0
	for _, n = range pe {
		if _, ok := n.(*ArgVarLit); ok {
			spreads++
		}
	}
	_, lastIsSpread := lastArgVarLit(pe)
	if spreads <= 1 && (spreads == 0 || lastIsSpread) {
		for _, n = range pe {
			switch t := n.(type) {
			case *ArgVarLit:
				args.Args.Var = t
			default:
				args.Args.Values = append(args.Args.Values, t)
			}
		}
	} else {
		args.Args.Values = append(args.Args.Values, pe...)
	}

	for _, n = range e.NamedElements {
		switch t := n.(type) {
		case *KeyValueLit:
			na := &NamedArgExpr{}
			switch t := t.Key.(type) {
			case *StrLit:
				na.Lit = t
			case *IdentExpr:
				na.Ident = t
			case *ParenExpr:
				na.Exp = t
			default:
				na.Exp = EParen(t, 0, 0)
			}
			args.NamedArgs.Names = append(args.NamedArgs.Names, na)
			args.NamedArgs.Values = append(args.NamedArgs.Values, t.Value)
		case *KeyValuePairLit:
			switch t2 := t.Key.(type) {
			case *IdentExpr:
				args.NamedArgs.Names = append(args.NamedArgs.Names, &NamedArgExpr{Ident: t2})
			case *StrLit:
				args.NamedArgs.Names = append(args.NamedArgs.Names, &NamedArgExpr{Lit: t2})
			case *TypedIdentExpr:
				if strict {
					err = NewExpectedError(t2, &StrLit{}, &IdentExpr{})
					return
				}
				args.NamedArgs.Names = append(args.NamedArgs.Names, &NamedArgExpr{Ident: t2.Ident})
			default:
				if strict {
					err = NewExpectedError(t2, &StrLit{}, &IdentExpr{})
				} else {
					err = NewExpectedError(t2, &StrLit{}, &IdentExpr{}, &TypedIdentExpr{})
				}
				return
			}
			args.NamedArgs.Values = append(args.NamedArgs.Values, t.Value)
		case *NamedArgVarLit:
			args.NamedArgs.Names = append(args.NamedArgs.Names, &NamedArgExpr{Var: true, Exp: t.Value})
			args.NamedArgs.Values = append(args.NamedArgs.Values, nil)
		}
	}
	return
}

func (e *MultiParenExpr) ToFuncParams() (params FuncParams, err *NodeError) {
	params.LParen = e.LParen.Pos
	params.RParen = e.RParen.Pos

	var (
		i int
		n Expr
	)

exps:
	for i, n = range e.PositionalElements {
		if ti := PtrParam(n); ti != nil { // `(p *array)`
			n = ti
		} else if av, _ := n.(*ArgVarLit); av != nil {
			if ti := PtrParam(av.Value); ti != nil { // `(*xs *int)`
				n = &ArgVarLit{TokenPos: av.TokenPos, Value: ti}
			}
		}
		switch t := n.(type) {
		case *IdentExpr:
			params.Args.Values = append(params.Args.Values, &TypedIdentExpr{Ident: t})
		case *TypedIdentExpr:
			params.Args.Values = append(params.Args.Values, t)
		case *ArgVarLit:
			switch t2 := t.Value.(type) {
			case *IdentExpr:
				params.Args.Var = &TypedIdentExpr{Ident: t2}
				break exps
			case *TypedIdentExpr:
				params.Args.Var = t2
				break exps
			default:
				err = NewExpectedError(t.Value, &IdentExpr{})
				return
			}
		default:
			err = NewExpectedError(t, &IdentExpr{}, &TypedIdentExpr{}, &ArgVarLit{})
			return
		}
	}

	if i < len(e.PositionalElements)-1 {
		err = NewUnExpectedError(e.PositionalElements[i])
		return
	}

nexps:
	for i, n = range e.NamedElements {
		switch t := n.(type) {
		case *KeyValuePairLit:
			key := t.Key
			if ti := PtrParam(key); ti != nil { // `(; n *int = 0)`
				key = ti
			}
			switch t2 := key.(type) {
			case *IdentExpr:
				params.NamedArgs.Names = append(params.NamedArgs.Names, &TypedIdentExpr{Ident: t2})
				params.NamedArgs.Values = append(params.NamedArgs.Values, t.Value)
			case *TypedIdentExpr:
				params.NamedArgs.Names = append(params.NamedArgs.Names, t2)
				params.NamedArgs.Values = append(params.NamedArgs.Values, t.Value)
			default:
				err = NewExpectedError(t2, &IdentExpr{}, &TypedIdentExpr{})
				return
			}
		case *NamedArgVarLit:
			switch t2 := t.Value.(type) {
			case *IdentExpr:
				params.NamedArgs.Var = t2
				break nexps
			case *TypedIdentExpr:
				params.NamedArgs.Var = t2.Ident
				break nexps
			default:
				err = NewExpectedError(t2, &IdentExpr{}, &TypedIdentExpr{})
				return
			}
		default:
			err = NewExpectedError(t, &KeyValuePairLit{}, &NamedArgVarLit{})
			return
		}
	}

	if i < len(e.NamedElements)-1 {
		err = NewUnExpectedError(e.NamedElements[i])
	}

	return
}

// ToFuncHeaderParams parses the positional list as a *function header* signature
// (a `meti` header or a `<…>` func-header value): a bare positional entry is a
// *type*, not a param name, so `(int)` yields the unnamed typed param `(_ int)`
// (and `(mod.T)` likewise). Entries already written as `name type`
// (*TypedIdentExpr) are kept as-is. Otherwise it behaves like ToFuncParams.
func (e *MultiParenExpr) ToFuncHeaderParams() (FuncParams, *NodeError) {
	// asType makes an unnamed typed param `_ T` from a type expression, flattening
	// a `T1|T2|…` union into the multi-type list.
	asType := func(x Expr) *TypedIdentExpr {
		parts := unionTypeExprs(x)
		types := make([]*TypeExpr, len(parts))
		for i, p := range parts {
			types[i] = EType(p)
		}
		return &TypedIdentExpr{Ident: EEmptyIdent(x.Pos()), Type: types}
	}
	isType := func(n Expr) bool {
		switch t := n.(type) {
		case *IdentExpr:
			return !t.Empty && t.Name != "_"
		case *SelectorExpr:
			return true
		case *BinaryExpr:
			return t.Token == token.Or
		}
		return false
	}
	for i, n := range e.PositionalElements {
		if isType(n) {
			e.PositionalElements[i] = asType(n)
			continue
		}
		if v, ok := n.(*ArgVarLit); ok && isType(v.Value) {
			v.Value = asType(v.Value)
		}
	}
	return e.ToFuncParams()
}

// unionTypeExprs flattens a `T1 | T2 | …` type union (a left-nested `|`
// BinaryExpr) into its individual type expressions; a non-union yields itself.
func unionTypeExprs(e Expr) []Expr {
	if b, _ := e.(*BinaryExpr); b != nil && b.Token == token.Or {
		return append(unionTypeExprs(b.LHS), unionTypeExprs(b.RHS)...)
	}
	return []Expr{e}
}

// SelectorExpr represents a selector expression.
type SelectorExpr struct {
	X   Expr
	Sel Expr
}

func (e *SelectorExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *SelectorExpr) Pos() source.Pos {
	return e.X.Pos()
}

// End returns the position of first character immediately after the node.
func (e *SelectorExpr) End() source.Pos {
	return e.Sel.End()
}

func (e *SelectorExpr) String() string {
	r := parenColonBase(e.X) + "."
	if s, _ := e.Sel.(*StrLit); s != nil {
		if s.CanIdent() {
			return r + s.Value()
		}
		return r + "(" + s.Literal + ")"
	}
	return r + e.Sel.String()
}

func (e *SelectorExpr) GetX() Expr {
	return e.X
}

func (e *SelectorExpr) GetY() Expr {
	return e.Sel
}

func (e *SelectorExpr) WriteCode(ctx *CodeWriteContext) {
	writeColonBase(ctx, e.X)
	ctx.WriteSingleByte('.')
	if s, _ := e.Sel.(*StrLit); s != nil {
		if s.CanIdent() {
			ctx.WriteString(s.Value())
		} else {
			ctx.WriteString("(", s.Literal, ")")
		}
	} else {
		e.Sel.WriteCode(ctx)
	}
}

// NullishSelectorExpr represents a selector expression.
type NullishSelectorExpr struct {
	Expr Expr
	Sel  Expr
}

func (e *NullishSelectorExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *NullishSelectorExpr) Pos() source.Pos {
	return e.Expr.Pos()
}

// End returns the position of first character immediately after the node.
func (e *NullishSelectorExpr) End() source.Pos {
	return e.Sel.End()
}

func (e *NullishSelectorExpr) String() string {
	r := parenColonBase(e.Expr) + "?."
	if s, _ := e.Sel.(*StrLit); s != nil {
		if s.CanIdent() {
			return r + s.Value()
		}
		return r + "(" + s.Literal + ")"
	}
	return r + e.Sel.String()
}

func (e *NullishSelectorExpr) GetX() Expr {
	return e.Expr
}

func (e *NullishSelectorExpr) GetY() Expr {
	return e.Sel
}

func (e *NullishSelectorExpr) WriteCode(ctx *CodeWriteContext) {
	writeColonBase(ctx, e.Expr)
	ctx.WriteString("?.")
	if s, _ := e.Sel.(*StrLit); s != nil {
		if s.CanIdent() {
			ctx.WriteString(s.Value())
		} else {
			ctx.WriteString("(", s.Literal, ")")
		}
	} else {
		e.Sel.WriteCode(ctx)
	}
}

// SliceExpr represents a slice expression.
type SliceExpr struct {
	Expr   Expr
	LBrack source.Pos
	Low    Expr
	High   Expr
	RBrack source.Pos
}

func (e *SliceExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *SliceExpr) Pos() source.Pos {
	return e.Expr.Pos()
}

// End returns the position of first character immediately after the node.
func (e *SliceExpr) End() source.Pos {
	return e.RBrack + 1
}

func (e *SliceExpr) String() string {
	var low, high string
	if e.Low != nil {
		low = e.Low.String()
	}
	if e.High != nil {
		high = e.High.String()
	}
	return parenColonBase(e.Expr) + "[" + low + ":" + high + "]"
}

func (e *SliceExpr) WriteCode(ctx *CodeWriteContext) {
	writeColonBase(ctx, e.Expr)
	ctx.WriteSingleByte('[')
	if e.Low != nil {
		e.Low.WriteCode(ctx)
	}
	ctx.WriteSingleByte(':')
	if e.High != nil {
		e.High.WriteCode(ctx)
	}
	ctx.WriteSingleByte(']')
}

// UnaryExpr represents an unary operator expression.
type UnaryExpr struct {
	Expr     Expr
	Token    token.Token
	TokenPos source.Pos
}

func (e *UnaryExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *UnaryExpr) Pos() source.Pos {
	return e.Expr.Pos()
}

// End returns the position of first character immediately after the node.
func (e *UnaryExpr) End() source.Pos {
	return e.Expr.End()
}

func (e *UnaryExpr) String() string {
	if e.Token == token.Null {
		return "(" + e.Expr.String() + " == nil)"
	}
	if e.Token == token.NotNull {
		return "(" + e.Expr.String() + " != nil)"
	}
	return "(" + e.Token.String() + e.Expr.String() + ")"
}

// signUnderSign reports whether e is a `+`/`-` over another, which written
// together read as `++`/`--`.
func signUnderSign(e *UnaryExpr) bool {
	in, ok := e.Expr.(*UnaryExpr)
	isSign := func(t token.Token) bool { return t == token.Add || t == token.Sub }
	return ok && isSign(e.Token) && isSign(in.Token)
}

func (e *UnaryExpr) WriteCode(ctx *CodeWriteContext) {
	if ctx.MinimalParens {
		switch e.Token {
		case token.Null:
			writeOperand(ctx, e.Expr, token.Equal.Precedence(), false)
			ctx.WriteString(" == nil")
		case token.NotNull:
			writeOperand(ctx, e.Expr, token.Equal.Precedence(), false)
			ctx.WriteString(" != nil")
		default:
			ctx.WriteString(e.Token.String())
			// a sign under a sign is spaced (`- -x` is not `--x`); an operand
			// of an operator is parenthesized; `!!x` is as it is
			if signUnderSign(e) {
				ctx.WriteSingleByte(' ')
				e.Expr.WriteCode(ctx)
			} else if exprPrecedence(e.Expr) != 0 {
				ctx.WriteSingleByte('(')
				e.Expr.WriteCode(ctx)
				ctx.WriteSingleByte(')')
			} else {
				e.Expr.WriteCode(ctx)
			}
		}
		return
	}
	ctx.WriteSingleByte('(')

	switch e.Token {
	case token.Null:
		e.Expr.WriteCode(ctx)
		ctx.WriteString(" == nil")
	case token.NotNull:
		e.Expr.WriteCode(ctx)
		ctx.WriteString(" != nil")
	default:
		ctx.WriteString(e.Token.String())
		e.Expr.WriteCode(ctx)
	}

	ctx.WriteSingleByte(')')
}

// CallExprPositionalArgs represents a call expression arguments.
type CallExprPositionalArgs struct {
	Values []Expr
	Var    *ArgVarLit
}

func (a *CallExprPositionalArgs) AppendValues(e ...Expr) {
	a.Values = append(a.Values, e...)
}

func (a *CallExprPositionalArgs) Valid() bool {
	return len(a.Values) > 0 || a.Var != nil
}

func (a *CallExprPositionalArgs) String() string {
	var s []string
	for _, v := range a.Values {
		s = append(s, v.String())
	}
	if a.Var != nil {
		s = append(s, a.Var.String())
	}
	return strings.Join(s, ", ")
}

func (a *CallExprPositionalArgs) WriteCodeWithNamed(ctx *CodeWriteContext, inNewLine, hasNamed bool) {
	values := a.Values

	if a.Var != nil {
		values = append(values, a.Var)
	}

	if l := len(values); l > 0 {
		if l == 1 && !hasNamed {
			values[0].WriteCode(ctx)
		} else {
			ctx.WriteItemsSep(
				inNewLine,
				len(values),
				", ",
				"",
				func(i int) {
					values[i].WriteCode(ctx)
				},
				func(newLine bool) {
					if newLine {
						ctx.WriteSecondLine()
					}
				})
		}
	}
}

type NamedArgExpr struct {
	Lit   *StrLit
	Ident *IdentExpr
	Exp   Expr
	Var   bool
}

func (e *NamedArgExpr) Name() string {
	if e.Lit != nil {
		return e.Lit.Value()
	}
	return e.Ident.Name
}

func (e *NamedArgExpr) String() string {
	var prefix string
	if e.Var {
		prefix = "**"
	}
	return prefix + e.Expr().String()
}

func (e *NamedArgExpr) Expr() Expr {
	if e.Lit != nil {
		return e.Lit
	}
	if e.Ident != nil {
		return e.Ident
	}
	return e.Exp
}

func (e *NamedArgExpr) WriteCode(ctx *CodeWriteContext) {
	if e.Var {
		ctx.WriteString("**")
	}
	e.Expr().WriteCode(ctx)
}

// CallExprNamedArgs represents a call expression keyword arguments.
type CallExprNamedArgs struct {
	Names  []*NamedArgExpr
	Values []Expr
}

func (a *CallExprNamedArgs) Var() *NamedArgExpr {
	if len(a.Names) > 0 {
		v := a.Names[len(a.Names)-1]
		if v.Var {
			return v
		}
	}
	return nil
}

func (a *CallExprNamedArgs) Append(name *NamedArgExpr, value Expr) *CallExprNamedArgs {
	a.Names = append(a.Names, name)
	a.Values = append(a.Values, value)
	return a
}

func (a *CallExprNamedArgs) AppendE(name Expr, value Expr) *CallExprNamedArgs {
	ne := new(NamedArgExpr)
	switch t := name.(type) {
	case *IdentExpr:
		ne.Ident = t
	case *StrLit:
		ne.Lit = t
	default:
		ne.Exp = t
	}
	a.Names = append(a.Names, ne)
	a.Values = append(a.Values, value)
	return a
}

func (a *CallExprNamedArgs) AppendFlagE(name Expr) *CallExprNamedArgs {
	return a.AppendE(name, nil)
}

func (a *CallExprNamedArgs) AppendS(name string, value Expr) *CallExprNamedArgs {
	a.Names = append(a.Names, &NamedArgExpr{Ident: &IdentExpr{Name: name}})
	a.Values = append(a.Values, value)
	return a
}

func (a *CallExprNamedArgs) AppendFlags(name ...string) *CallExprNamedArgs {
	for _, name := range name {
		a.Names = append(a.Names, &NamedArgExpr{Ident: &IdentExpr{Name: name}})
		a.Values = append(a.Values, nil)
	}
	return a
}

func (a *CallExprNamedArgs) Prepend(name *NamedArgExpr, value Expr) *CallExprNamedArgs {
	a.Names = append([]*NamedArgExpr{name}, a.Names...)
	a.Values = append([]Expr{value}, a.Values...)
	return a
}

func (a *CallExprNamedArgs) Get(name NamedArgExpr) (index int, value Expr) {
	names := name.String()
	index = -1
	for i, expr := range a.Names {
		if expr.String() == names {
			return i, a.Values[i]
		}
	}
	return
}

func (a *CallExprNamedArgs) Valid() bool {
	return len(a.Names) > 0
}

func (a *CallExprNamedArgs) NamesExpr() (r []Expr) {
	for _, v := range a.Names {
		r = append(r, v.Expr())
	}
	return r
}

func (a *CallExprNamedArgs) String() string {
	var s []string
	do := func(i int, name *NamedArgExpr) (es string) {
		if name.Var {
			return name.String()
		}

		if name.Exp != nil {
			es = "["
		}
		es += name.Expr().String()

		if v := a.Values[i]; v == nil {
			es += "=" + (&FlagLit{Value: true}).String()
		} else if f, _ := v.(*FuncDefLit); f != nil {
			es += f.String()
		} else {
			es += "=" + a.Values[i].String()
		}
		if name.Exp != nil {
			es += "]"
		}
		return
	}

	for i, name := range a.Names {
		s = append(s, do(i, name))
	}
	return strings.Join(s, ", ")
}

func (a *CallExprNamedArgs) WriteCode(ctx *CodeWriteContext, inNewLime, hasPositional bool) {
	a.WriteCodeWithFlag(inNewLime, hasPositional, ctx)
}

func (a *CallExprNamedArgs) writeItemCode(i int, ctx *CodeWriteContext) {
	name := a.Names[i]
	if name.Var {
		name.WriteCode(ctx)
		return
	}

	if name.Exp != nil {
		ctx.WriteSingleByte('[')
		defer ctx.WriteSingleByte(']')
	}

	if v := a.Values[i]; v == nil {
		if name.Lit != nil && name.Lit.CanIdent() {
			ctx.WriteString(name.Lit.Value())
		} else if name.Ident != nil {
			ctx.WriteString(name.Ident.String())
		} else {
			name.Expr().WriteCode(ctx)
		}
	} else {
		switch f := v.(type) {
		case *FuncDefLit:
			ctx.WriteString(name.Expr().String())
			f.WriteCode(ctx)
		case *FuncWithMethodsExpr:
			ctx.WriteString(name.Expr().String())
			ctx.WriteString(" ")
			f.WriteCode(ctx)
		default:
			ctx.WriteString(name.Expr().String() + "=")
			v.WriteCode(ctx)
		}
	}
}

func (a *CallExprNamedArgs) WriteCodeWithFlag(inNewLine, hasPositional bool, ctx *CodeWriteContext) {
	if l := len(a.Names); l > 0 {
		if l == 1 && !hasPositional {
			ctx.WriteString("; ")
			a.writeItemCode(0, ctx)
		} else {
			var skip int
			if inNewLine {
				if !hasPositional {
					ctx.WriteString(";\n")
				}

				ctx.Depth++

				ctx.WriteString(ctx.CurrentPrefix())

				if hasPositional {
					ctx.WriteString("; ")
				}

				a.writeItemCode(0, ctx)
				ctx.Depth--

				if l > 1 {
					ctx.WriteString(",")
				} else {
					ctx.WriteString("\n")
				}
				skip++
			} else {
				ctx.WriteString("; ")
			}

			ctx.WriteItems(
				inNewLine,
				len(a.Names)-skip,
				func(i int) {
					a.writeItemCode(i+skip, ctx)
				},
				func(nl bool) {
					if nl {
						ctx.WriteSecondLine()
					}
				})
		}
	}
}

type CalleeKeywordExpr struct {
	TokenPos source.Pos
	Literal  string
}

func (c *CalleeKeywordExpr) Pos() source.Pos {
	return c.TokenPos
}

func (c *CalleeKeywordExpr) End() source.Pos {
	return c.TokenPos + source.Pos(len(token.Callee.String()))
}

func (c *CalleeKeywordExpr) String() string {
	return c.Literal
}

func (c *CalleeKeywordExpr) ExprNode() {
}

func (c *CalleeKeywordExpr) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteString(c.Literal)
}

type ArgsKeywordExpr struct {
	TokenPos source.Pos
	Literal  string
}

func (c *ArgsKeywordExpr) Pos() source.Pos {
	return c.TokenPos
}

func (c *ArgsKeywordExpr) End() source.Pos {
	return c.TokenPos + source.Pos(len(c.Literal))
}

func (c *ArgsKeywordExpr) String() string {
	return c.Literal
}

func (c *ArgsKeywordExpr) ExprNode() {
}

func (c *ArgsKeywordExpr) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteString(c.Literal)
}

type NamedArgsKeywordExpr struct {
	TokenPos source.Pos
	Literal  string
}

func (c *NamedArgsKeywordExpr) Pos() source.Pos {
	return c.TokenPos
}

func (c *NamedArgsKeywordExpr) End() source.Pos {
	return c.TokenPos + source.Pos(len(c.Literal))
}

func (c *NamedArgsKeywordExpr) String() string {
	return c.Literal
}

func (c *NamedArgsKeywordExpr) ExprNode() {
}

func (c *NamedArgsKeywordExpr) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteString(c.Literal)
}

type BlockExpr struct {
	*BlockStmt
}

func (b BlockExpr) ExprNode() {}

// ThrowExpr represents an throw expression.
type ThrowExpr struct {
	ThrowPos source.Pos
	Expr     Expr
}

func (s *ThrowExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (s *ThrowExpr) Pos() source.Pos {
	return s.ThrowPos
}

// End returns the position of first character immediately after the node.
func (s *ThrowExpr) End() source.Pos {
	return s.Expr.End()
}

func (s *ThrowExpr) String() string {
	var expr string
	if s.Expr != nil {
		expr = s.Expr.String()
	}
	return "throw " + expr
}

func (s *ThrowExpr) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteString("throw ")
	s.Expr.WriteCode(ctx)
}

// ReturnExpr represents an return expression.
type ReturnExpr struct {
	Return
}

func (s *ReturnExpr) ExprNode() {}

type MixedTextExpr struct {
	StartLit ast.Literal
	EndLit   ast.Literal
	Stmt     MixedTextStmt
}

func (e *MixedTextExpr) ExprNode() {}

func (e *MixedTextExpr) Pos() source.Pos {
	return e.StartLit.Pos
}

func (e *MixedTextExpr) End() source.Pos {
	return e.EndLit.End()
}

func (e *MixedTextExpr) String() string {
	var b strings.Builder
	if e.Stmt.Flags.Has(RemoveLeftSpaces) {
		b.WriteByte('-')
	}
	b.WriteString(e.StartLit.Value)
	b.WriteString(e.Stmt.String())
	b.WriteString(e.EndLit.Value)
	if e.Stmt.Flags.Has(RemoveRightSpaces) {
		b.WriteByte('-')
	}
	return b.String()
}

func (e *MixedTextExpr) WriteCode(ctx *CodeWriteContext) {
	if e.Stmt.Lit.Value == "" {
		ctx.WriteString(`""`)
	} else {
		ctx.WriteSingleByte('(')
		if e.Stmt.Flags.Has(RemoveLeftSpaces) {
			ctx.WriteSingleByte('-')
		}
		ctx.WriteString(e.StartLit.Value)
		e.Stmt.WriteCode(ctx)
		ctx.WriteString(e.EndLit.Value)
		if e.Stmt.Flags.Has(RemoveRightSpaces) {
			ctx.WriteSingleByte('-')
		}
		ctx.WriteSingleByte(')')
	}
}

type FuncWithMethodsStmt struct {
	FuncWithMethodsExpr
}

func (f FuncWithMethodsStmt) StmtNode() {
}

// FuncWithMethodsExpr represents the function with methods expression.
type FuncWithMethodsExpr struct {
	FuncToken TokenLit
	LBrace    source.Pos
	RBrace    source.Pos
	NameExpr  Expr
	Methods   []*FuncMethod
	Doc       *ast.CommentGroup // doc comment preceding the func; or nil
	// Meta is the optional `[k=v, …]` metadata block preceding the func; it
	// is the function's, read as `fn.@meta`.
	Meta *KeyValueArrayLit
}

func (e *FuncWithMethodsExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *FuncWithMethodsExpr) Pos() source.Pos {
	if e.FuncToken.Pos != source.NoPos {
		return e.FuncToken.Pos
	}
	if e.NameExpr != nil {
		return e.NameExpr.Pos()
	}
	return e.LBrace
}

// End returns the position of first character immediately after the node.
func (e *FuncWithMethodsExpr) End() source.Pos {
	return e.RBrace + 1
}

func (e *FuncWithMethodsExpr) NameIdent() *IdentExpr {
	if e.NameExpr == nil {
		return nil
	}
	return IdentOfSelector(e.NameExpr)
}

func (e *FuncWithMethodsExpr) Funcs() (f Exprs) {
	f = make(Exprs, len(e.Methods))
	for i, m := range e.Methods {
		f[i] = m.Func()
	}
	return
}

func (e *FuncWithMethodsExpr) String() string {
	var b strings.Builder
	if e.FuncToken.Valid() {
		b.WriteString(e.FuncToken.Token.String())
		b.WriteString(" ")
	}
	if e.NameExpr != nil {
		b.WriteString(e.NameExpr.String())
		b.WriteString(" ")
	}
	b.WriteString("{")
	if len(e.Methods) > 0 {
		for _, m := range e.Methods {
			b.WriteString(m.String())
			b.WriteString("; ")
		}
	}
	b.WriteString("}")
	return b.String()
}

func (e *FuncWithMethodsExpr) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteLeadDoc(e.Doc)
	writeMeta(ctx, e.Meta)
	if e.FuncToken.Pos != source.NoPos {
		ctx.WriteString(e.FuncToken.Token.String())
		ctx.WriteString(" ")
	}
	if e.NameExpr != nil {
		ctx.WriteString(e.NameExpr.String())
		ctx.WriteString(" ")
	}

	ctx.WriteString("{")
	comments := methodComments(ctx, e.Methods, e.LBrace, e.RBrace)
	ctx.WriteItemsSep(ctx.HasPrefix(), len(e.Methods), "; ", "\n", func(i int) {
		comments[i].writeLead(ctx)
		e.Methods[i].WriteCode(ctx)
		comments[i].writeTrail(ctx)
	}, func(newLine bool) {
		if newLine {
			ctx.WriteSecondLine()
		}
	})
	if len(e.Methods) > 0 && ctx.HasPrefix() {
		ctx.WritePrefix()
	}
	ctx.WriteString("}")
}

type FuncMethod struct {
	// TypeParams are the method's type parameters, `name[R](…)` (issue #23)
	TypeParams []*TypedIdentExpr
	Params     FuncParams
	Return     []*TypedIdentExpr
	Body       *BlockStmt
	LambdaPos  source.Pos
	BodyExpr   Expr
	Doc        *ast.CommentGroup // doc comment preceding the method header; or nil
	// Override reports whether the method header was prefixed with `~`, so
	// re-adding an existing signature replaces it instead of erroring.
	Override bool
	// Meta is the `[k=v, …]` metadata carried onto the compiled function (used by
	// class properties, whose accessor overload carries the member's metadata).
	Meta *KeyValueArrayLit
}

func (m *FuncMethod) Pos() source.Pos {
	return m.Params.Pos()
}

func (m *FuncMethod) End() source.Pos {
	if m.BodyExpr != nil {
		return m.BodyExpr.Pos()
	}
	return m.Body.End()
}

func (m *FuncMethod) String() string {
	var b strings.Builder
	if m.Override {
		b.WriteString("~")
	}
	b.WriteString(FormatTypeParams(m.TypeParams))
	b.WriteString(m.Params.String())
	b.WriteString(FormatFuncReturn(m.Return))
	b.WriteString(" ")
	if m.BodyExpr != nil {
		b.WriteString("=> ")
		b.WriteString(m.BodyExpr.String())
	} else {
		b.WriteString(m.Body.String())
	}
	return b.String()
}

func (m *FuncMethod) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteLeadDoc(m.Doc)
	if m.Override {
		ctx.WriteString("~")
	}
	ctx.WriteString(FormatTypeParams(m.TypeParams))
	m.Params.WriteCode(ctx)
	WriteFuncReturn(ctx, m.Return)
	ctx.WriteString(" ")
	if m.BodyExpr != nil {
		ctx.WriteString("=> ")
		m.BodyExpr.WriteCode(ctx)
	} else {
		m.Body.WriteCode(ctx)
	}
}

// ParamsEmpty reports whether the accessor was declared with no parameters (`()`).
func (m *FuncMethod) ParamsEmpty() bool {
	return m.Params.Args.Var == nil && len(m.Params.Args.Values) == 0 &&
		m.Params.NamedArgs.Var == nil && len(m.Params.NamedArgs.Names) == 0
}

func (m *FuncMethod) Func() *FuncExpr {
	return &FuncExpr{
		Type: &FuncType{
			FuncPos:    m.Params.Pos(),
			FuncHeader: FuncHeader{TypeParams: m.TypeParams, Params: m.Params, Return: m.Return},
		},
		Body:      m.Body,
		BodyExpr:  m.BodyExpr,
		LambdaPos: m.LambdaPos,
		Override:  m.Override,
		Meta:      m.Meta,
	}
}

// PropStmt represents a property declaration statement, e.g.
// `prop name { () { ... } (v int) { ... } }`.
type PropStmt struct {
	PropExpr
}

func (s PropStmt) StmtNode() {}

// PropExpr represents a property expression: a named value defined by one
// or more accessor methods, sharing the func-with-methods body syntax but
// introduced by the `prop` keyword. A method with no parameters is the getter
// and a method with one parameter is a setter.
type PropExpr struct {
	PropToken TokenLit
	LBrace    source.Pos
	RBrace    source.Pos
	NameExpr  Expr
	Methods   []*FuncMethod
	Doc       *ast.CommentGroup // doc comment preceding the prop; or nil
}

func (e *PropExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *PropExpr) Pos() source.Pos {
	if e.PropToken.Pos != source.NoPos {
		return e.PropToken.Pos
	}
	if e.NameExpr != nil {
		return e.NameExpr.Pos()
	}
	return e.LBrace
}

// End returns the position of first character immediately after the node.
func (e *PropExpr) End() source.Pos {
	return e.RBrace + 1
}

func (e *PropExpr) NameIdent() *IdentExpr {
	if e.NameExpr == nil {
		return nil
	}
	return IdentOfSelector(e.NameExpr)
}

func (e *PropExpr) Funcs() (f Exprs) {
	f = make(Exprs, len(e.Methods))
	for i, m := range e.Methods {
		f[i] = m.Func()
	}
	return
}

// single reports whether the property was written in the single-accessor form
// `prop name(params) {body}` (no surrounding braces).
func (e *PropExpr) single() bool {
	return e.LBrace == source.NoPos && len(e.Methods) == 1
}

func (e *PropExpr) String() string {
	var b strings.Builder
	if e.PropToken.Valid() {
		b.WriteString(e.PropToken.Token.String())
	}
	// A getter-only single accessor prints without empty accessor parens:
	// `prop [name] [<ret>] => expr`.
	if e.single() {
		m := e.Methods[0]
		if m.BodyExpr != nil && m.ParamsEmpty() {
			if e.NameExpr != nil {
				b.WriteString(" ")
				b.WriteString(e.NameExpr.String())
			}
			b.WriteString(FormatFuncReturn(m.Return))
			b.WriteString(" => ")
			b.WriteString(m.BodyExpr.String())
			return b.String()
		}
		if e.PropToken.Valid() {
			b.WriteString(" ")
		}
		if e.NameExpr != nil {
			b.WriteString(e.NameExpr.String())
		}
		b.WriteString(m.String())
		return b.String()
	}
	if e.PropToken.Valid() {
		b.WriteString(" ")
	}
	if e.NameExpr != nil {
		b.WriteString(e.NameExpr.String())
		b.WriteString(" ")
	}
	b.WriteString("{")
	for _, m := range e.Methods {
		b.WriteString(m.String())
		b.WriteString("; ")
	}
	b.WriteString("}")
	return b.String()
}

func (e *PropExpr) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteLeadDoc(e.Doc)
	if e.PropToken.Pos != source.NoPos {
		ctx.WriteString(e.PropToken.Token.String())
	}

	// A getter-only single accessor formats without empty accessor parens:
	// `prop [name] [<ret>] => expr` (a setter or block-body accessor keeps them).
	if e.single() {
		m := e.Methods[0]
		if m.BodyExpr != nil && m.ParamsEmpty() {
			if e.NameExpr != nil {
				ctx.WriteString(" ")
				ctx.WriteString(e.NameExpr.String())
			}
			WriteFuncReturn(ctx, m.Return)
			ctx.WriteString(" => ")
			m.BodyExpr.WriteCode(ctx)
			return
		}
		if e.PropToken.Pos != source.NoPos {
			ctx.WriteString(" ")
		}
		if e.NameExpr != nil {
			ctx.WriteString(e.NameExpr.String())
		}
		m.WriteCode(ctx)
		return
	}

	if e.PropToken.Pos != source.NoPos {
		ctx.WriteString(" ")
	}
	if e.NameExpr != nil {
		ctx.WriteString(e.NameExpr.String())
		ctx.WriteString(" ")
	}
	ctx.WriteString("{")
	ctx.WriteItemsSep(ctx.HasPrefix(), len(e.Methods), "; ", "\n", func(i int) {
		e.Methods[i].WriteCode(ctx)
	}, func(newLine bool) {
		if newLine {
			ctx.WriteSecondLine()
		}
	})
	if len(e.Methods) > 0 && ctx.HasPrefix() {
		ctx.WritePrefix()
	}
	ctx.WriteString("}")
}

// MethodInterfaceStmt is the statement form of a method interface, e.g.
// `meti Name { () }`, which binds the interface to a const.
type MethodInterfaceStmt struct {
	MethodInterfaceExpr
}

func (s MethodInterfaceStmt) StmtNode() {}

// MethodInterfaceExpr is a set of required function headers introduced by the
// `meti` keyword: `meti { () }`, `meti { (), (v) <int> }`, `meti Name { … }`.
// Each header is a FuncHeaderExpr written without the surrounding angle
// brackets.
type MethodInterfaceExpr struct {
	MetiToken TokenLit
	NameExpr  Expr
	LBrace    source.Pos
	RBrace    source.Pos
	Headers   []*FuncHeaderExpr
	// Shortcut reports the single-method `meti <header>` form (one header, no
	// braces); it is preserved by WriteCode.
	Shortcut bool
	Doc      *ast.CommentGroup // doc comment preceding the meti; or nil
}

func (e *MethodInterfaceExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *MethodInterfaceExpr) Pos() source.Pos {
	if e.MetiToken.Pos != source.NoPos {
		return e.MetiToken.Pos
	}
	if e.NameExpr != nil {
		return e.NameExpr.Pos()
	}
	return e.LBrace
}

// End returns the position of first character immediately after the node.
func (e *MethodInterfaceExpr) End() source.Pos {
	return e.RBrace + 1
}

func (e *MethodInterfaceExpr) NameIdent() *IdentExpr {
	if e.NameExpr == nil {
		return nil
	}
	return IdentOfSelector(e.NameExpr)
}

func (e *MethodInterfaceExpr) String() string {
	var b strings.Builder
	// Preserve the shortcut form `met<h1, …>` (bracket-less headers).
	if e.Shortcut && len(e.Headers) > 0 {
		b.WriteString(e.MetiToken.Token.String())
		if e.NameExpr != nil {
			b.WriteString(" ")
			b.WriteString(e.NameExpr.String())
		}
		b.WriteString("<")
		for i, h := range e.Headers {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(h.FuncHeader.String())
		}
		b.WriteString(">")
		return b.String()
	}
	if e.MetiToken.Valid() {
		b.WriteString(e.MetiToken.Token.String())
		b.WriteString(" ")
	}
	if e.NameExpr != nil {
		b.WriteString(e.NameExpr.String())
		b.WriteString(" ")
	}
	b.WriteString("{")
	for _, h := range e.Headers {
		b.WriteString(h.FuncHeader.String())
		b.WriteString("; ")
	}
	b.WriteString("}")
	return b.String()
}

// armsInNewLine reports whether the headers should be one per line.
func (e *MethodInterfaceExpr) headersInNewLine(ctx *CodeWriteContext) bool {
	if ctx.HasPrefix() {
		// A header carrying a doc forces the one-per-line layout so the doc can
		// sit on its own line above the header.
		for _, h := range e.Headers {
			if ctx.isClaimedDoc(h.Doc) {
				return true
			}
		}
	}
	return ctx.HasPrefix() && ctx.Flags.Has(CodeWriteContextFlagFormatMethodInterfaceInNewLine)
}

func (e *MethodInterfaceExpr) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteLeadDoc(e.Doc)
	// Preserve the shortcut form `met<h1, …>`. When formatting several headers,
	// put each on its own indented line, without commas.
	if e.Shortcut && len(e.Headers) > 0 {
		ctx.WriteString(e.MetiToken.Token.String())
		if e.NameExpr != nil {
			ctx.WriteString(" ")
			ctx.WriteString(e.NameExpr.String())
		}
		ctx.WriteString("<")
		if ctx.HasPrefix() && len(e.Headers) > 1 {
			ctx.Depth++
			for _, h := range e.Headers {
				ctx.WritePrefixedLine()
				ctx.WriteString(h.FuncHeader.String())
			}
			ctx.Depth--
			ctx.WritePrefixedLine()
		} else {
			for i, h := range e.Headers {
				if i > 0 {
					ctx.WriteString(", ")
				}
				ctx.WriteString(h.FuncHeader.String())
			}
		}
		ctx.WriteString(">")
		return
	}
	if e.MetiToken.Pos != source.NoPos {
		ctx.WriteString(e.MetiToken.Token.String())
		ctx.WriteString(" ")
	}
	if e.NameExpr != nil {
		ctx.WriteString(e.NameExpr.String())
		ctx.WriteString(" ")
	}
	ctx.WriteString("{")
	if e.headersInNewLine(ctx) {
		ctx.Depth++
		for i := range e.Headers {
			if i > 0 {
				ctx.WriteString(",")
			}
			ctx.WriteSemi()
			ctx.WriteLeadDoc(e.Headers[i].Doc)
			ctx.WriteString(e.Headers[i].FuncHeader.String())
		}
		ctx.Depth--
		ctx.WriteSemi()
	} else {
		for i := range e.Headers {
			if i > 0 {
				ctx.WriteString(",")
			}
			ctx.WriteString(" ")
			ctx.WriteString(e.Headers[i].FuncHeader.String())
		}
		if len(e.Headers) > 0 {
			ctx.WriteString(" ")
		}
	}
	ctx.WriteString("}")
}

// FuncExpr represents a function literal.
type FuncExpr struct {
	Type      *FuncType
	Body      *BlockStmt
	LambdaPos source.Pos
	BodyExpr  Expr
	Doc       *ast.CommentGroup // associated doc comment (`/?`, `/??`, `/???`); or nil
	// Override reports whether a `met` declaration was written `met ~name(…)`,
	// so re-adding an existing method signature replaces it instead of erroring.
	Override bool
	// Meta is the optional `[k=v, …]` metadata block preceding the func; it
	// compiles to a KeyValueArray on the function, read as `fn.@meta`.
	Meta *KeyValueArrayLit
}

func (e *FuncExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *FuncExpr) Pos() source.Pos {
	if e.Type == nil {
		if e.BodyExpr != nil {
			return e.BodyExpr.Pos()
		}
		return e.Body.Pos()
	}
	return e.Type.Pos()
}

// End returns the position of first character immediately after the node.
func (e *FuncExpr) End() source.Pos {
	if e.BodyExpr != nil {
		return e.BodyExpr.End()
	}
	return e.Body.End()
}

func (e *FuncExpr) prefix() (s string) {
	if e.Type != nil {
		if e.Type.FuncPos != 0 {
			if len(e.Type.Token.Literal) > 0 {
				s = e.Type.Token.Literal
			} else {
				s = "func"
			}
		}
		if t := e.Type.String(); len(t) > 0 {
			if e.Type.NameExpr != nil && len(s) > 0 {
				s += " "
			}
			if e.Override {
				s += "~"
			}
			s += t + " "
		}
	} else {
		s = "func"
	}
	return
}

func (e *FuncExpr) String() string {
	s := e.prefix()
	if e.BodyExpr != nil {
		s += "=> " + e.BodyExpr.String()
	} else {
		s += e.Body.String()
	}
	return s
}

func (e *FuncExpr) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteLeadDoc(e.Doc)
	writeMeta(ctx, e.Meta)
	if e.Type != nil {
		var kw string
		if e.Type.FuncPos != 0 {
			if len(e.Type.Token.Literal) > 0 {
				kw = e.Type.Token.Literal
			} else {
				kw = "func"
			}
		}
		ctx.WriteString(kw)
		if e.Type.NameExpr != nil && len(kw) > 0 {
			ctx.WriteString(" ")
		}
		if e.Override {
			ctx.WriteString("~")
		}
		e.Type.WriteCode(ctx)
		ctx.WriteString(" ")
	} else {
		ctx.WriteString("func")
	}

	if e.BodyExpr != nil {
		ctx.WriteString("=> ")
		e.BodyExpr.WriteCode(ctx)
	} else {
		e.Body.WriteCode(ctx)
	}
}

// ClosureExpr represents a function closure literal.
type ClosureExpr struct {
	ast.NodeData
	TypeParams []*TypedIdentExpr
	Params     FuncParams
	Return     []*TypedIdentExpr
	Lambda     Token
	Body       Expr
}

func (e *ClosureExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *ClosureExpr) Pos() source.Pos {
	return e.Params.Pos()
}

// End returns the position of first character immediately after the node.
func (e *ClosureExpr) End() source.Pos {
	return e.Body.End()
}

func (e *ClosureExpr) sep() string {
	if e.Lambda.Valid() {
		return " " + e.Lambda.Token.String()
	}
	return ""
}

func (e *ClosureExpr) String() string {
	return FormatTypeParams(e.TypeParams) + e.Params.String() + FormatFuncReturn(e.Return) + e.sep() + " " + e.Body.String()
}

func (e *ClosureExpr) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteString(FormatTypeParams(e.TypeParams))
	e.Params.WriteCode(ctx)
	WriteFuncReturn(ctx, e.Return)
	ctx.WriteString(e.sep(), " ")
	if block, ok := e.Body.(*BlockExpr); ok {
		block.WriteCode(ctx)
	} else {
		e.Body.WriteCode(ctx)
	}
}

type MethodExpr struct {
	Expr
}

// DictExpr represents a map literal.
type DictExpr struct {
	LBrace   source.Pos
	Elements []*DictElementLit
	RBrace   source.Pos
}

func (e *DictExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *DictExpr) Pos() source.Pos {
	return e.LBrace
}

// End returns the position of first character immediately after the node.
func (e *DictExpr) End() source.Pos {
	return e.RBrace + 1
}

func (e *DictExpr) String() string {
	var elements []string
	for _, m := range e.Elements {
		elements = append(elements, m.String())
	}
	return "{" + strings.Join(elements, ", ") + "}"
}

func (e *DictExpr) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteSingleByte('{')
	if l := len(e.Elements); l > 0 {
		if l == 1 {
			ctx.WriteSingleByte(' ')
			e.Elements[0].WriteCode(ctx)
			ctx.WriteSingleByte(' ')
		} else {
			write := func(i int) { e.Elements[i].WriteCode(ctx) }
			done := func(newLine bool) {
				if newLine {
					ctx.WriteSecondLine()
				}
			}
			if ctx.hasCommentInRange(e.Pos(), e.End()) {
				// A comment inside the dict forbids collapsing it; keep each item's
				// trailing comment attached.
				ctx.WriteItemsWithComments(len(e.Elements), ",", e.LBrace, e.RBrace,
					func(i int) Node { return e.Elements[i] }, write, done)
				ctx.WritePrefix()
				ctx.WriteSingleByte('}')
				return
			}
			inLineLine := ctx.DecideNewLine(
				CodeWriteContextFlagFormatDictItemInNewLine, len(e.Elements), ", ", 1, write)
			ctx.WriteItemsSep(inLineLine, len(e.Elements), ", ", "", write, done)
			if inLineLine {
				ctx.WritePrefix()
			}
		}
	}
	ctx.WriteSingleByte('}')
}

// ArrayExpr represents an array literal.
type ArrayExpr struct {
	Elements []Expr
	LBrack   source.Pos
	RBrack   source.Pos
}

func (e *ArrayExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *ArrayExpr) Pos() source.Pos {
	return e.LBrack
}

// End returns the position of first character immediately after the node.
func (e *ArrayExpr) End() source.Pos {
	return e.RBrack + 1
}

func (e *ArrayExpr) String() string {
	var elements []string
	for _, m := range e.Elements {
		elements = append(elements, m.String())
	}
	return "[" + strings.Join(elements, ", ") + "]"
}

func (e *ArrayExpr) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteSingleByte('[')
	if l := len(e.Elements); l > 0 {
		if l == 1 {
			e.Elements[0].WriteCode(ctx)
		} else {
			write := func(i int) { e.Elements[i].WriteCode(ctx) }
			if ctx.hasCommentInRange(e.Pos(), e.End()) {
				// A comment inside the array forbids collapsing it; write one item
				// per line and keep each item's trailing comment attached (closing
				// mirrors the non-greedy branch below).
				ctx.WriteItemsWithComments(len(e.Elements), ",", e.LBrack, e.RBrack,
					func(i int) Node { return e.Elements[i] }, write,
					func(newLine bool) {
						if newLine {
							ctx.WriteSecondLine()
						}
					})
				ctx.WritePrefix()
				ctx.WriteSingleByte(']')
				return
			}
			inNewLine := ctx.DecideNewLine(
				CodeWriteContextFlagFormatArrayItemInNewLine, len(e.Elements), ", ", 1, write)
			if inNewLine && ctx.Flags.Has(CodeWriteContextFlagFormatNewLineCalc) {
				// greedy: pack items onto each line, no comma at a wrap, content
				// indented one level (no extra indent for continuation lines).
				ctx.Depth++
				ctx.WriteSecondLine()
				ctx.WritePrefix()
				ctx.WriteGreedy(len(e.Elements), ", ", "", write)
				ctx.WriteSecondLine()
				ctx.Depth--
				ctx.WritePrefix()
			} else {
				ctx.WriteItemsSep(
					inNewLine,
					len(e.Elements),
					", ",
					"",
					write,
					func(newLine bool) {
						if newLine {
							ctx.WriteSecondLine()
						}
					})
				if inNewLine {
					ctx.WritePrefix()
				}
			}
		}
	}
	ctx.WriteSingleByte(']')
}

type Ptr struct {
	TokenPos source.Pos
	Expr
}

func (e *Ptr) String() string {
	return "&(" + e.Expr.String() + ")"
}

func (e *Ptr) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteSingleByte('&')
	e.Expr.WriteCode(ctx)
}

type ComputedExpr struct {
	StartPos source.Pos
	EndPos   source.Pos
	Stmts    Stmts
}

func (e *ComputedExpr) ExprNode() {}

func (e *ComputedExpr) Pos() source.Pos {
	if e.StartPos > 0 {
		return e.StartPos
	}
	return e.Stmts[0].Pos()
}

func (e *ComputedExpr) End() source.Pos {
	if e.EndPos > 0 {
		return e.EndPos
	}
	return e.Stmts[len(e.Stmts)-1].End()
}

func (e *ComputedExpr) String() string {
	return "(= " + e.Stmts.String() + ")"
}

func (e *ComputedExpr) WriteCode(ctx *CodeWriteContext) {
	if len(e.Stmts) == 1 {
		ctx.WriteString("(= ")
		e.Stmts[0].WriteCode(ctx)
		ctx.WriteSingleByte(')')
	} else {
		(&BlockStmt{
			LBrace: Lit("(=", e.StartPos),
			RBrace: Lit(")", e.StartPos),
			Stmts:  e.Stmts,
		}).WriteCode(ctx)
	}
}

type ToRaw struct {
	TokenPos source.Pos
	Expr     Expr
}

func (r *ToRaw) Pos() source.Pos {
	if r.TokenPos > 0 {
		return r.TokenPos
	}
	return r.Expr.Pos()
}

func (r *ToRaw) End() source.Pos {
	return r.Expr.End()
}

func (r *ToRaw) String() string {
	return "raw " + r.Expr.String()
}

func (r *ToRaw) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteString("raw ")
	r.Expr.WriteCode(ctx)
}

func (r *ToRaw) ExprNode() {
}

// ComprehensionClause is one clause of a comprehension: a `for k, v in iter`
// generator (For == true) or an `if cond` filter (For == false).
type ComprehensionClause struct {
	For      bool
	Key      *IdentExpr // for k, v in ...; nil when only a value var is given
	Value    *IdentExpr // for v in ...
	Iterable Expr
	Cond     Expr // if cond
}

func (c *ComprehensionClause) String() string {
	if !c.For {
		return "if " + c.Cond.String()
	}
	var b strings.Builder
	b.WriteString("for ")
	if c.Key != nil {
		b.WriteString(c.Key.String())
		b.WriteString(", ")
	}
	b.WriteString(c.Value.String())
	b.WriteString(" in ")
	b.WriteString(c.Iterable.String())
	return b.String()
}

func (c *ComprehensionClause) WriteCode(ctx *CodeWriteContext) {
	if !c.For {
		ctx.WriteString("if ")
		c.Cond.WriteCode(ctx)
		return
	}
	ctx.WriteString("for ")
	if c.Key != nil {
		c.Key.WriteCode(ctx)
		ctx.WriteString(", ")
	}
	c.Value.WriteCode(ctx)
	ctx.WriteString(" in ")
	c.Iterable.WriteCode(ctx)
}

func comprehensionClausesString(clauses []*ComprehensionClause) string {
	var b strings.Builder
	for _, cl := range clauses {
		b.WriteString(" ")
		b.WriteString(cl.String())
	}
	return b.String()
}

func writeComprehensionClauses(ctx *CodeWriteContext, clauses []*ComprehensionClause) {
	for _, cl := range clauses {
		ctx.WriteString(" ")
		cl.WriteCode(ctx)
	}
}

// ArrayComprehension represents `[elem for x in it if cond ...]`.
type ArrayComprehension struct {
	LBrack  source.Pos
	Element Expr
	Clauses []*ComprehensionClause
	RBrack  source.Pos
}

func (e *ArrayComprehension) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *ArrayComprehension) Pos() source.Pos { return e.LBrack }

// End returns the position of first character immediately after the node.
func (e *ArrayComprehension) End() source.Pos { return e.RBrack + 1 }

func (e *ArrayComprehension) String() string {
	return "[" + e.Element.String() + comprehensionClausesString(e.Clauses) + "]"
}
func (e *ArrayComprehension) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteString("[")
	e.Element.WriteCode(ctx)
	writeComprehensionClauses(ctx, e.Clauses)
	ctx.WriteString("]")
}

// DictComprehension represents `{k1: v1, [ke]: ve, ... for x in it if cond}`.
// Each iteration assigns every element into the dict being built; element keys
// may be static (`name:`) or computed (`[expr]:`). Inside value expressions the
// special variable `_` refers to the dict being built.
type DictComprehension struct {
	LBrace   source.Pos
	Elements []*DictElementLit
	Clauses  []*ComprehensionClause
	RBrace   source.Pos
}

func (e *DictComprehension) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *DictComprehension) Pos() source.Pos { return e.LBrace }

// End returns the position of first character immediately after the node.
func (e *DictComprehension) End() source.Pos { return e.RBrace + 1 }

func (e *DictComprehension) String() string {
	var b strings.Builder
	b.WriteString("{")
	for i, el := range e.Elements {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(el.String())
	}
	b.WriteString(comprehensionClausesString(e.Clauses))
	b.WriteString("}")
	return b.String()
}
func (e *DictComprehension) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteString("{")
	for i, el := range e.Elements {
		if i > 0 {
			ctx.WriteString(", ")
		}
		el.WriteCode(ctx)
	}
	writeComprehensionClauses(ctx, e.Clauses)
	ctx.WriteString("}")
}

// MatchArm is a single arm of a MatchExpr. A normal arm has one or more Conds,
// matched against the subject with OR semantics (`A, B: …`); the `else` arm has
// no Conds. Exactly one of Result (expression form `conds: result`) or Body
// (statement form `conds { body }`) is set.
type MatchArm struct {
	Conds  []Expr     // conditions (OR); empty for the else arm
	Result Expr       // `conds: result`
	Body   *BlockStmt // `conds { body }`
	// ElsePos is the position of the else arm's `else`.
	ElsePos source.Pos
	// orig is the arm of the source a sorted copy is of (orderedArms).
	orig *MatchArm
}

// Pos is the position of the arm's first condition (its `else`).
func (a *MatchArm) Pos() source.Pos {
	if len(a.Conds) > 0 {
		return a.Conds[0].Pos()
	}
	return a.ElsePos
}

// End is the position right after the arm's result or body.
func (a *MatchArm) End() source.Pos {
	if a.Body != nil {
		return a.Body.End()
	}
	if a.Result != nil {
		return a.Result.End()
	}
	return a.Pos()
}

// IsElse reports whether this arm is the default `else` arm.
func (a *MatchArm) IsElse() bool { return len(a.Conds) == 0 }

func (a *MatchArm) writeConds(ctx *CodeWriteContext) {
	if a.IsElse() {
		ctx.WriteString("else")
		return
	}
	for i, c := range a.Conds {
		if i > 0 {
			ctx.WriteString(", ")
		}
		c.WriteCode(ctx)
	}
}

func (a *MatchArm) String() string {
	var b strings.Builder
	if a.IsElse() {
		b.WriteString("else")
	} else {
		for i, c := range a.Conds {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(c.String())
		}
	}
	if a.Body != nil {
		b.WriteString(" ")
		b.WriteString(a.Body.String())
	} else {
		b.WriteString(": ")
		b.WriteString(a.Result.String())
	}
	return b.String()
}

func (a *MatchArm) writeResult(ctx *CodeWriteContext) {
	if a.Body != nil {
		ctx.WriteString(" ")
		a.Body.WriteCode(ctx)
	} else {
		ctx.WriteString(": ")
		a.Result.WriteCode(ctx)
	}
}

func (a *MatchArm) WriteCode(ctx *CodeWriteContext) {
	a.writeConds(ctx)
	a.writeResult(ctx)
}

// writeWrapped renders the arm in the multi-line match layout: the conditions
// are packed greedily onto the line and continue on a new (same-indent) line
// only when the next condition would overflow ctx.MaxColumns; no comma is
// written at such a line break. The result/body follows the last condition.
func (a *MatchArm) writeWrapped(ctx *CodeWriteContext) {
	if a.IsElse() {
		ctx.WriteString("else")
		a.writeResult(ctx)
		return
	}
	// continuation lines are indented one extra level relative to the arm.
	ctx.Depth++
	for i, c := range a.Conds {
		if i == 0 {
			c.WriteCode(ctx)
			continue
		}
		w, _ := ctx.measure(0, func() { c.WriteCode(ctx) })
		if ctx.Column()+len(", ")+w > ctx.maxColumns() {
			ctx.WriteSemi() // newline + prefix, no comma
			c.WriteCode(ctx)
		} else {
			ctx.WriteString(", ")
			c.WriteCode(ctx)
		}
	}
	ctx.Depth--
	a.writeResult(ctx)
}

// MatchExpr represents a PHP8-like match: `match subject { cond: result, ... }`
// (expression form, yields a value) or `match subject { cond { body }, ... }`
// (statement form, runs the matching block). Each arm holds one or more
// conditions compared against the subject with strict equality; the first arm
// with a matching condition wins. An optional `else` arm is the default. When
// nothing matches and there is no `else`, the match yields nil.
type MatchExpr struct {
	MatchPos source.Pos
	Expr     Expr // subject
	Arms     []*MatchArm
	LBrace   source.Pos
	RBrace   source.Pos
}

func (e *MatchExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *MatchExpr) Pos() source.Pos { return e.MatchPos }

// End returns the position of first character immediately after the node.
func (e *MatchExpr) End() source.Pos { return e.RBrace + 1 }

// IsStmt reports whether the match uses statement-form (block) arms.
func (e *MatchExpr) IsStmt() bool {
	for _, a := range e.Arms {
		if a.Body != nil {
			return true
		}
	}
	return false
}

// header renders the `match ` or `match <subject> ` prefix, omitting the subject
// for a subject-less `match { … }` (Expr == nil, sugar for `match true`).
func (e *MatchExpr) header() string {
	if e.Expr == nil {
		return "match "
	}
	return "match " + e.Expr.String() + " "
}

// writeHeader writes the `match ` / `match <subject> ` prefix to ctx, omitting
// the subject for a subject-less match (Expr == nil).
func (e *MatchExpr) writeHeader(ctx *CodeWriteContext) {
	ctx.WriteString("match ")
	if e.Expr != nil {
		e.Expr.WriteCode(ctx)
		ctx.WriteString(" ")
	}
}

func (e *MatchExpr) String() string {
	var b strings.Builder
	b.WriteString(e.header())
	b.WriteString("{")
	for i, a := range e.Arms {
		if i > 0 {
			b.WriteString("; ") // arms are separated by `;`; conditions by `,`
		} else {
			b.WriteString(" ")
		}
		b.WriteString(a.String())
	}
	if len(e.Arms) > 0 {
		b.WriteString(" ")
	}
	b.WriteString("}")
	return b.String()
}

// wrap reports whether the match should use the multi-line arm layout. Without
// NEW_LINE_CALC it honours the per-form force flag (expression vs statement);
// with NEW_LINE_CALC it wraps only when the inline rendering would overflow
// ctx.MaxColumns (a single overflowing arm is enough).
func (e *MatchExpr) wrap(ctx *CodeWriteContext) bool {
	if !ctx.HasPrefix() || len(e.Arms) == 0 {
		return false
	}
	flag := CodeWriteContextFlagFormatMatchExprArmsInNewLine
	if e.IsStmt() {
		flag = CodeWriteContextFlagFormatMatchStmtArmsInNewLine
	}
	if !ctx.Flags.Has(CodeWriteContextFlagFormatNewLineCalc) {
		return ctx.Flags.Has(flag)
	}
	width, multiline := ctx.measure(ctx.Column(), func() {
		e.writeInline(ctx)
	})
	return multiline || width > ctx.maxColumns()
}

// writeInline renders the whole match on a single line:
// `match subj { a, b, else }`.
func (e *MatchExpr) writeInline(ctx *CodeWriteContext) {
	arms := e.orderedArms()
	e.writeHeader(ctx)
	ctx.WriteString("{")
	for i, a := range arms {
		if i > 0 {
			ctx.WriteString(";") // arms separated by `;` (conditions by `,`)
		}
		ctx.WriteString(" ")
		a.WriteCode(ctx)
	}
	if len(arms) > 0 {
		ctx.WriteString(" ")
	}
	ctx.WriteString("}")
}

// writeWrapped renders the multi-line layout: one arm per line, no comma
// between arms (the newline separates them); within an arm the conditions wrap
// greedily.
func (e *MatchExpr) writeWrapped(ctx *CodeWriteContext) {
	arms := e.orderedArms()
	// each arm's comments, claimed in the order written: they follow it
	comments := map[*MatchArm]*itemComments{}
	if e.LBrace.IsValid() && e.RBrace.IsValid() {
		for i, ic := range ctx.claimBodyComments(len(e.Arms), e.LBrace, e.RBrace, func(i int) Node { return e.Arms[i] }) {
			comments[e.Arms[i]] = ic
		}
	}
	e.writeHeader(ctx)
	ctx.WriteString("{")
	ctx.Depth++
	for _, a := range arms {
		ctx.WriteSemi() // newline + prefix
		ic := comments[a]
		if a.orig != nil {
			ic = comments[a.orig]
		}
		ic.writeLead(ctx)
		a.writeWrapped(ctx)
		ic.writeTrail(ctx)
	}
	ctx.Depth--
	ctx.WriteSemi()
	ctx.WriteString("}")
}

func (e *MatchExpr) WriteCode(ctx *CodeWriteContext) {
	if e.wrap(ctx) || ctx.HasPrefix() && e.LBrace.IsValid() && ctx.hasCommentInRange(e.LBrace, e.RBrace) {
		// a comment inside forbids collapsing it
		e.writeWrapped(ctx)
		return
	}
	e.writeInline(ctx)
}

// orderedArms returns the arms in render order. When every non-else arm's
// conditions are primitive literals of a single comparable kind (all numeric or
// all string), the conditions within each arm and the arms themselves are
// sorted ascending, with the `else` arm kept last. Otherwise the source order
// is preserved.
func (e *MatchExpr) orderedArms() []*MatchArm {
	if !e.sortableArms() {
		return e.Arms
	}
	arms := make([]*MatchArm, 0, len(e.Arms))
	for _, a := range e.Arms {
		if a.IsElse() {
			arms = append(arms, a)
			continue
		}
		conds := append([]Expr(nil), a.Conds...)
		sort.SliceStable(conds, func(i, j int) bool {
			return matchCondLess(conds[i], conds[j])
		})
		arms = append(arms, &MatchArm{Conds: conds, Result: a.Result, Body: a.Body, ElsePos: a.ElsePos, orig: a})
	}
	sort.SliceStable(arms, func(i, j int) bool {
		switch {
		case arms[i].IsElse():
			return false
		case arms[j].IsElse():
			return true
		default:
			return matchCondLess(arms[i].Conds[0], arms[j].Conds[0])
		}
	})
	return arms
}

// sortableArms reports whether the arms can be sorted: there is at least one
// non-else arm and every condition is a primitive literal of one common kind.
func (e *MatchExpr) sortableArms() bool {
	kind, has := -1, false
	for _, a := range e.Arms {
		if a.IsElse() {
			continue
		}
		if len(a.Conds) == 0 {
			return false
		}
		for _, c := range a.Conds {
			k, _, _, ok := matchCondKey(c)
			if !ok {
				return false
			}
			if kind == -1 {
				kind = k
			} else if kind != k {
				return false
			}
			has = true
		}
	}
	return has
}

// matchCondKey extracts a sort key from a condition expression. kind 0 is
// numeric (int/uint/float/char/bool) and kind 1 is string; ok is false when the
// expression is not a primitive literal.
func matchCondKey(e Expr) (kind int, num float64, str string, ok bool) {
	switch t := e.(type) {
	case *IntLit:
		return 0, float64(t.Value), "", true
	case *UintLit:
		return 0, float64(t.Value), "", true
	case *FloatLit:
		return 0, t.Value, "", true
	case *CharLit:
		return 0, float64(t.Value), "", true
	case *BoolLit:
		if t.Value {
			return 0, 1, "", true
		}
		return 0, 0, "", true
	case *StrLit:
		return 1, 0, t.Value(), true
	case *RawStrLit:
		return 1, 0, t.Literal, true
	}
	return 0, 0, "", false
}

// matchCondLess compares two primitive-literal conditions of the same kind.
func matchCondLess(a, b Expr) bool {
	ka, na, sa, _ := matchCondKey(a)
	_, nb, sb, _ := matchCondKey(b)
	if ka == 1 {
		return sa < sb
	}
	return na < nb
}

// OrExpr represents an error-fallback expression: `expr or fallback`.
// If evaluating Expr throws an error, Fallback is evaluated instead, with the
// caught error bound to the local `$err`. The whole expression yields the value
// of Expr on success, or the value of Fallback when Expr throws.
type OrExpr struct {
	Expr     Expr
	Fallback Expr
	OrPos    source.Pos
}

func (e *OrExpr) ExprNode() {}

// Pos returns the position of first character belonging to the node.
func (e *OrExpr) Pos() source.Pos {
	return e.Expr.Pos()
}

// End returns the position of first character immediately after the node.
func (e *OrExpr) End() source.Pos {
	return e.Fallback.End()
}

func (e *OrExpr) String() string {
	return e.Expr.String() + " or " + e.Fallback.String()
}

func (e *OrExpr) WriteCode(ctx *CodeWriteContext) {
	e.Expr.WriteCode(ctx)
	ctx.WriteString(" or ")
	e.Fallback.WriteCode(ctx)
}

// ArrayTypeExpr is a slice written where a type goes: `[]int`, `[][]str` — the
// `[]` repeated is the nesting depth — and `[]<int|str>`, where the angle
// brackets envelope several types the element may be. `[]int` is the short form
// of `[]<int>`: one type needs no envelope.
//
// Inside the envelope the element types are read by the same parser as a
// parameter's, so a slice of function headers is `[]<<(x int) <ret any>>`.
type ArrayTypeExpr struct {
	// TypePos is the `type` of an array type written as a value (`type []int`,
	// `type [2]str`); NoPos where a type goes (a parameter, a field, a cast).
	TypePos source.Pos
	LBrack  source.Pos
	// Depth is how many levels were written: 1 for `[]int`, 3 for `[][][]int`.
	Depth int
	// Dims are the sizes of the levels, by level: nil for a `[]` level (no
	// size), `[2]`, `[..3]`, `[2..]`, `[2..5]` otherwise; nil when no level has
	// one.
	Dims []*ArrayDim
	// Types are the types the element may be: one, or several when the envelope
	// was used.
	Types []*TypeExpr
	// Enveloped says the element types were written inside `<…>`. `[]int` is the
	// SHORT FORM of `[]<int>` — one type needs no envelope — and both print
	// short.
	Enveloped bool
	RAngle    source.Pos
}

func (e *ArrayTypeExpr) ExprNode() {}

func (e *ArrayTypeExpr) Pos() source.Pos {
	if e.TypePos.IsValid() {
		return e.TypePos
	}
	return e.LBrack
}

func (e *ArrayTypeExpr) End() source.Pos {
	if e.Enveloped && e.RAngle.IsValid() {
		return e.RAngle + 1
	}
	if len(e.Types) > 0 {
		return e.Types[len(e.Types)-1].End()
	}
	return e.LBrack + 2
}

func (e *ArrayTypeExpr) String() string {
	var b strings.Builder
	if e.TypePos.IsValid() {
		b.WriteString("type ")
	}
	b.WriteString(ArrayDimsString(e.Depth, e.Dims))

	names := make([]string, len(e.Types))
	for i, t := range e.Types {
		names[i] = t.String()
	}

	// one type needs no envelope: `[]<int>` is written `[]int`
	if len(names) == 1 {
		b.WriteString(names[0])
	} else {
		b.WriteString("<" + strings.Join(names, " | ") + ">")
	}
	return b.String()
}

func (e *ArrayTypeExpr) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteString(e.String())
}

// PtrTypeExpr is a pointer type written where a type goes: `*int`, `*array`,
// `*[]str`, `*<int|str>` — it accepts a `ptr` (see the `&` operator) whose
// current value is one of Types. As with an array type, one type needs no
// envelope: `*int` is the short form of `*<int>`.
type PtrTypeExpr struct {
	Star source.Pos
	// Types are the types the pointed-to value may be.
	Types []*TypeExpr
	// Enveloped says the types were written inside `<…>`.
	Enveloped bool
	RAngle    source.Pos
}

func (e *PtrTypeExpr) ExprNode() {}

func (e *PtrTypeExpr) Pos() source.Pos { return e.Star }

func (e *PtrTypeExpr) End() source.Pos {
	if e.Enveloped && e.RAngle.IsValid() {
		return e.RAngle + 1
	}
	if len(e.Types) > 0 {
		return e.Types[len(e.Types)-1].End()
	}
	return e.Star + 1
}

func (e *PtrTypeExpr) String() string {
	names := make([]string, len(e.Types))
	for i, t := range e.Types {
		names[i] = t.String()
	}
	if len(names) == 1 {
		return "*" + names[0]
	}
	return "*<" + strings.Join(names, " | ") + ">"
}

func (e *PtrTypeExpr) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteString(e.String())
}

// PtrParam reinterprets `name * Type` — the way an expression parser reads a
// pointer-typed parameter such as `(p *array)`, which it cannot tell from a
// multiplication — as the typed identifier `name *Type`. It is used only where
// a parameter is expected (so `(a * b)` elsewhere stays a product); nil when e
// is not that shape.
func PtrParam(e Expr) *TypedIdentExpr {
	b, ok := e.(*BinaryExpr)
	if !ok || b.Token != token.Mul {
		return nil
	}
	name, ok := b.LHS.(*IdentExpr)
	if !ok {
		return nil
	}
	switch b.RHS.(type) {
	case *IdentExpr, *SelectorExpr:
	default:
		return nil
	}
	return &TypedIdentExpr{Ident: name, Type: []*TypeExpr{{Expr: &PtrTypeExpr{
		Star:  b.TokenPos,
		Types: []*TypeExpr{{Expr: b.RHS}},
	}}}}
}
