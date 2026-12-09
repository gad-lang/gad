// Copyright 2009 The ToInterface Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.golang file.

// Copyright (c) 2020-2023 Ozan Hacıbekiroğlu.
// Use of this source code is governed by a MIT License
// that can be found in the LICENSE file.

package node

import (
	"fmt"
	"strings"

	"github.com/gad-lang/gad/parser/ast"
	"github.com/gad-lang/gad/parser/source"
	"github.com/gad-lang/gad/repr"
	"github.com/gad-lang/gad/token"
)

// ----------------------------------------------------------------------------
// Declarations

type (
	// Spec node represents a single (non-parenthesized) variable declaration.
	// The Spec type stands for any of *ParamSpec or *ValueSpec.
	Spec interface {
		ast.Node
		Coder
		specNode()
	}
)

var _ Spec = (*ParamSpec)(nil)

// A ParamSpec node represents a parameter declaration
type ParamSpec struct {
	Ident *TypedIdentExpr
	Var   bool
}

// specNode() ensures that only spec nodes can be assigned to a Spec.
func (*ParamSpec) specNode() {}

// Pos returns the position of first character belonging to the spec.
func (s *ParamSpec) Pos() source.Pos { return s.Ident.Pos() }

// Pos returns the position of first character belonging to the spec.
func (s *ValueSpec) Pos() source.Pos {
	if s.Pattern != nil {
		// a destructuring (`var [a, b] = …`) has no idents of its own
		return s.Pattern.Pos()
	}
	return s.Idents[0].Pos()
}

// End returns the position of first character immediately after the spec.
func (s *ParamSpec) End() source.Pos {
	return s.Ident.End()
}

func (s *ParamSpec) String() string {
	str := s.Ident.String()
	if s.Var {
		str = "*" + str
	}
	return str
}

func (s *ParamSpec) WriteCode(ctx *CodeWriteContext) {
	if s.Var {
		ctx.WriteSingleByte('*')
	}
	s.Ident.WriteCode(ctx)
}

var _ Spec = (*NamedParamSpec)(nil)

// A NamedParamSpec node represents a named parameter declaration
type NamedParamSpec struct {
	Ident *TypedIdentExpr
	Value Expr
	Var   bool
	// AbsentDefault marks a `global` default written with `!?=` (apply only when
	// the name is absent) instead of `=` (apply when nil or absent).
	AbsentDefault bool
}

// specNode() ensures that only spec nodes can be assigned to a Spec.
func (*NamedParamSpec) specNode() {}

// Pos returns the position of first character belonging to the spec.
func (s *NamedParamSpec) Pos() source.Pos { return s.Ident.Pos() }

// End returns the position of first character immediately after the spec.
func (s *NamedParamSpec) End() source.Pos {
	if s.Value == nil {
		return s.Ident.End()
	}
	return s.Value.End()
}

func (s *NamedParamSpec) String() string {
	str := s.Ident.String()
	if s.Var {
		return "**" + str
	}
	if s.Value == nil {
		return str
	}
	return str + "=" + s.Value.String()
}

func (s *NamedParamSpec) WriteCode(ctx *CodeWriteContext) {
	if s.Var {
		ctx.WriteString("**")
		s.Ident.WriteCode(ctx)
	} else if s.Value == nil {
		s.Ident.WriteCode(ctx)
	} else {
		s.Ident.WriteCode(ctx)
		ctx.WriteSingleByte('=')
		s.Value.WriteCode(ctx)
	}
}

var _ Spec = (*ValueSpec)(nil)

// A ValueSpec node represents a variable declaration
type ValueSpec struct {
	Idents []*IdentExpr // TODO: slice is reserved for tuple assignment
	Values []Expr       // initial values; or nil
	// Pattern is a destructuring left side (`const { … } = v` / `const [ … ] = v`).
	// When set, Idents is empty and Values holds the single source expression.
	Pattern Expr
	// Types are the types of the idents, by their index (`var x T = v`,
	// `const k T? = v`): nil, or nil at an index, untyped.
	Types []*TypedIdentExpr
	Data  any               // iota
	Doc   *ast.CommentGroup // doc comment preceding the spec (linked to ident); or nil
}

// specNode() ensures that only spec nodes can be assigned to a Spec.
func (*ValueSpec) specNode() {}

// End returns the position of first character immediately after the spec.
func (s *ValueSpec) End() source.Pos {
	if n := len(s.Values); n > 0 && s.Values[n-1] != nil {
		return s.Values[n-1].End()
	}
	if s.Pattern != nil {
		return s.Pattern.End()
	}
	return s.Idents[len(s.Idents)-1].End()
}

func (s *ValueSpec) String() string {
	if s.Pattern != nil {
		if len(s.Values) > 0 && s.Values[0] != nil {
			return fmt.Sprintf("%s = %v", s.Pattern, s.Values[0])
		}
		return s.Pattern.String()
	}
	vals := make([]string, 0, len(s.Idents))
	for i := range s.Idents {
		name := s.Idents[i].String()
		if t := s.TypedAt(i); t != nil {
			name = t.String()
		}
		if s.Values[i] != nil {
			vals = append(vals, fmt.Sprintf("%s = %v", name, s.Values[i]))
		} else {
			vals = append(vals, name)
		}
	}
	return strings.Join(vals, ", ")
}

// TypedAt is the typed ident at i (`x T`, `x? T`); nil when it is untyped.
func (s *ValueSpec) TypedAt(i int) *TypedIdentExpr {
	if i < len(s.Types) && s.Types[i] != nil && (len(s.Types[i].Type) > 0 || s.Types[i].Nullable) {
		return s.Types[i]
	}
	return nil
}

// valueless reports whether the spec declares only identifiers (no initial
// values), e.g. `a, b, c`.
func (s *ValueSpec) valueless() bool {
	for _, v := range s.Values {
		if v != nil {
			return false
		}
	}
	return true
}

func (s *ValueSpec) WriteCode(ctx *CodeWriteContext) {
	// A spec doc preceding the ident is a lead doc (own line above); a doc
	// trailing the value is an inline doc kept on the same line after it.
	lead := isLeadDoc(s.Doc, s)
	if lead {
		ctx.WriteLeadDoc(s.Doc)
	}

	// A destructuring spec renders its pattern and source: `{ … } = v`.
	if s.Pattern != nil {
		s.Pattern.WriteCode(ctx)
		if len(s.Values) > 0 && s.Values[0] != nil {
			ctx.WriteString(" = ")
			s.Values[0].WriteCode(ctx)
		}
		if !lead {
			ctx.WriteTrailingDoc(s.Doc)
		}
		return
	}

	// A value-less spec wraps its identifiers greedily under NEW_LINE_CALC:
	// packed onto the line, continued on the next (extra-indented) line only on
	// overflow, with no comma at the break.
	if s.valueless() && ctx.Flags.Has(CodeWriteContextFlagFormatNewLineCalc) {
		ctx.Depth++
		ctx.WriteGreedy(len(s.Idents), ", ", "", func(i int) {
			s.Idents[i].WriteCode(ctx)
		})
		ctx.Depth--
		if !lead {
			ctx.WriteTrailingDoc(s.Doc)
		}
		return
	}

	last := len(s.Idents) - 1
	for i := range s.Idents {
		if t := s.TypedAt(i); t != nil {
			t.WriteCode(ctx)
		} else {
			s.Idents[i].WriteCode(ctx)
		}
		if s.Values[i] != nil {
			ctx.WriteString(" = ")
			s.Values[i].WriteCode(ctx)
		}
		if i != last {
			ctx.WriteString(", ")
		}
	}
	if !lead {
		ctx.WriteTrailingDoc(s.Doc)
	}
}

// Decl wraps methods for all declaration nodes.
type Decl interface {
	ast.Node
	declNode()
	Coder
}

var _ Decl = (*DeclStmt)(nil)

// A DeclStmt node represents a declaration in a statement list.
type DeclStmt struct {
	Decl // *GenDecl with VAR token
}

func (*DeclStmt) StmtNode() {}

var _ Decl = (*BadDecl)(nil)

// A BadDecl node is a placeholder for declarations containing
// syntax errors for which no correct declaration nodes can be
// created.
type BadDecl struct {
	From, To source.Pos // position range of bad declaration
}

// Pos returns the position of first character belonging to the node.
func (d *BadDecl) Pos() source.Pos { return d.From }

// End returns the position of first character immediately after the node.
func (d *BadDecl) End() source.Pos { return d.To }
func (*BadDecl) declNode()         {}
func (*BadDecl) String() string    { return repr.Quote("bad declaration") }

func (d *BadDecl) WriteCode(ctx *CodeWriteContext) {
	ctx.Printf("`bad decl from %v to %v`", d.From, d.To)
}

var _ Decl = (*GenDecl)(nil)

// A GenDecl node (generic declaration node) represents a variable declaration.
// A valid Lparen position (Lparen.Line > 0) indicates a parenthesized declaration.
//
// Relationship between Tok value and Specs element type:
//
//	token.Var     *ValueSpec
type GenDecl struct {
	TokPos source.Pos  // position of Tok
	Tok    token.Token // Var
	Lparen source.Pos  // position of '(', if any
	Specs  []Spec
	Rparen source.Pos        // position of ')', if any
	Doc    *ast.CommentGroup // associated doc comment (`/?`, `/??`, `/???`); or nil
}

// Pos returns the position of first character belonging to the node.
func (d *GenDecl) Pos() source.Pos { return d.TokPos }

// End returns the position of first character immediately after the node.
func (d *GenDecl) End() source.Pos {
	if d.Rparen.IsValid() {
		return d.Rparen + 1
	}
	return d.Specs[0].End()
}

func (*GenDecl) declNode() {}

func (d *GenDecl) String() string {
	var (
		sb                strings.Builder
		paren             = d.Lparen > 0
		namedParamPrinted bool
	)

	if !paren && len(d.Specs) > 0 {
		if _, ok := d.Specs[0].(*NamedParamSpec); ok {
			paren = true
		}
	}

	sb.WriteString(d.Tok.String())

	if paren {
		sb.WriteString(" (")
	} else {
		sb.WriteString(" ")
	}

	last := len(d.Specs) - 1
	for i := range d.Specs {
		if _, ok := d.Specs[i].(*NamedParamSpec); ok {
			if !namedParamPrinted {
				sb.WriteString("; ")
				namedParamPrinted = true
			}
		}

		sb.WriteString(d.Specs[i].String())
		if i != last {
			if _, ok := d.Specs[i].(*ParamSpec); ok {
				if _, ok := d.Specs[i+1].(*NamedParamSpec); ok {
					continue
				}
			}
			sb.WriteString(", ")
		}
	}

	if paren {
		sb.WriteString(")")
	}
	return sb.String()
}

// declaredUnion is the name and the union of a `type Name <T1|T2>`
// declaration (a const of a declared union); nil when d is not one.
func (d *GenDecl) declaredUnion() (*IdentExpr, *TypeUnionExpr) {
	if len(d.Specs) != 1 {
		return nil, nil
	}
	vs, ok := d.Specs[0].(*ValueSpec)
	if !ok || len(vs.Idents) != 1 || len(vs.Values) != 1 {
		return nil, nil
	}
	if u, ok := vs.Values[0].(*TypeUnionExpr); ok && u.Decl {
		return vs.Idents[0], u
	}
	return nil, nil
}

func (d *GenDecl) WriteCode(ctx *CodeWriteContext) {
	ctx.WriteLeadDoc(d.Doc)

	// a declared union — `type Name <T1|T2>` —, written as it was
	if name, u := d.declaredUnion(); u != nil {
		writeMeta(ctx, u.Meta)
		ctx.WriteString("type ")
		name.WriteCode(ctx)
		ctx.WriteString(" " + unionTypeSuffix(u))
		return
	}

	// A lone `var name = value` collapses to the short form `name := value`.
	if d.writeShortVar(ctx) {
		return
	}

	ctx.WriteString(d.Tok.String())

	// The items of an eligible var/const group are reordered (grouped by kind,
	// then by name) without changing name resolution; see decl_order.go.
	specs := d.specsForWrite()

	// A single spec is written without parentheses (`var x`, `const Pi = 1`),
	// except a lone named param which must keep them so the `;` survives
	// (`param (; x)`).
	paren := len(specs) > 1
	if !paren && len(specs) > 0 {
		if _, ok := specs[0].(*NamedParamSpec); ok {
			paren = true
		}
	}

	if !paren {
		ctx.WriteSingleByte(' ')
		if len(specs) > 0 {
			specs[0].WriteCode(ctx)
		}
		return
	}

	ctx.WriteString(" (")
	// each spec's comments, claimed in the order written: they follow it
	// wherever it is put, and a group with any is one spec a line
	var comments map[Spec]*itemComments
	if ctx.HasPrefix() {
		// (no `)` bounds the last: a group merged from statements ends
		// where its last spec does — setRparen —, before its comment)
		for i, ic := range ctx.claimBodyComments(len(d.Specs), d.Lparen, source.NoPos, func(i int) Node { return d.Specs[i] }) {
			if ic != nil {
				if comments == nil {
					comments = map[Spec]*itemComments{}
				}
				comments[d.Specs[i]] = ic
			}
		}
	}
	write := func(i int) { specs[i].WriteCode(ctx) }
	inNewLine := comments != nil || ctx.DecideNewLine(
		CodeWriteContextFlagFormatDeclItemInNewLine, len(specs), ", ", 1, write)

	// A group of only value-less specs wraps greedily under NEW_LINE_CALC:
	// packed onto the line, continued on the next line only on overflow, with no
	// comma at the break (content indented one level, no extra indent).
	if inNewLine && ctx.Flags.Has(CodeWriteContextFlagFormatNewLineCalc) && allValueless(specs) {
		ctx.Depth++
		ctx.WriteSecondLine()
		ctx.WritePrefix()
		ctx.WriteGreedy(len(specs), ", ", "", write)
		ctx.WriteSecondLine()
		ctx.Depth--
		ctx.WritePrefix()
		ctx.WriteSingleByte(')')
		return
	}

	if inNewLine {
		ctx.Depth++
	}

	namedStarted := false
	for i, sp := range specs {
		_, isNamed := sp.(*NamedParamSpec)
		startNamed := isNamed && !namedStarted

		if inNewLine {
			ctx.WriteSecondLine()
			ctx.WritePrefix()
			if startNamed {
				ctx.WriteString("; ")
			}
		} else {
			switch {
			case i == 0:
				if startNamed {
					ctx.WriteString("; ")
				}
			case startNamed:
				ctx.WriteString("; ")
			default:
				ctx.WriteString(", ")
			}
		}

		comments[sp].writeLead(ctx)
		sp.WriteCode(ctx)
		comments[sp].writeTrail(ctx)
		if isNamed {
			namedStarted = true
		}
	}

	if inNewLine {
		ctx.WriteSecondLine()
		ctx.Depth--
		ctx.WritePrefix()
	}
	ctx.WriteSingleByte(')')
}

// allValueless reports whether every spec is a value-less value spec.
func allValueless(specs []Spec) bool {
	for _, sp := range specs {
		vs, ok := sp.(*ValueSpec)
		if !ok || !vs.valueless() {
			return false
		}
	}
	return len(specs) > 0
}

func (d *GenDecl) Params() (positional []*ParamSpec, named []*NamedParamSpec) {
	if d.Tok != token.Param {
		return
	}

	for _, sp := range d.Specs {
		switch s := sp.(type) {
		case *NamedParamSpec:
			named = append(named, s)
		case *ParamSpec:
			positional = append(positional, s)
		}
	}

	return
}
