// A modified version ToInterface and Tengo parsers.

// Copyright (c) 2020-2023 Ozan Hacıbekiroğlu.
// Use of this source code is governed by a MIT License
// that can be found in the LICENSE file.

// Copyright (c) 2019 Daniel Kang.
// Use of this source code is governed by a MIT License
// that can be found in the LICENSE.tengo file.

// Copyright 2009 The ToInterface Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE.golang file.

package parser

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/gad-lang/gad/internal"
	"github.com/gad-lang/gad/parser/ast"
	"github.com/gad-lang/gad/parser/node"
	"github.com/gad-lang/gad/parser/source"
	"github.com/gad-lang/gad/token"
	"github.com/shopspring/decimal"
)

type bailout struct{}

var stmtStart = map[token.Token]bool{
	token.Param:    true,
	token.Global:   true,
	token.Var:      true,
	token.Const:    true,
	token.Break:    true,
	token.Continue: true,
	token.For:      true,
	token.If:       true,
	token.Return:   true,
	token.Try:      true,
	token.Throw:    true,
}

// Parser parses the Tengo source files. It's based on ToInterface's parser
// implementation.
type Parser struct {
	File    *source.File
	Errors  ErrorList
	Scanner ScannerInterface
	Token   PToken
	// indexDepth > 0 inside the brackets of an index or a slice: there `end`
	// is the last index (node.IndexEndExpr).
	indexDepth       int
	tokenBuffer      []PToken
	PrevToken        PToken
	ExprLevel        int        // < 0: in control clause, >= 0: in expression
	syncPos          source.Pos // last sync position
	syncCount        int        // number of advance calls without progress
	Trace            bool
	indent           int
	mode             Mode
	TraceOut         io.Writer
	comments         []*ast.CommentGroup
	ParseStmtHandler func() node.Stmt
	InCode           bool
	BlockStart       token.Token
	BlockEnd         token.Token
	ScanFunc         func() PToken
	pipes            int
	postScan         func(p *Parser)

	inHeader bool

	// noInOp suppresses `in` as the membership operator while parsing a for-in
	// header's left-hand side, so `for x in y` keeps `in` as the for-in
	// separator. Parentheses reset it (`for (x in y)` → `in` is the operator).
	noInOp bool
	// noRangeOp stops a binary expression at `..`: the minimum of a size of an
	// array type (`[n-1..n+1]int`), whose `..` is the size's own.
	noRangeOp bool

	// leadComment is the doc comment group (`/?`, `/??`, `/???`) immediately
	// preceding the current token, on the line directly above it; lineComment
	// is the doc comment trailing the previous token on the same line. Both are
	// refreshed by Next and consumed by the decl/func parsers to populate Doc
	// fields. Only doc comments (see isDocCommentGroup) are tracked here;
	// regular `//` and `/* */` comments flow only into p.comments.
	leadComment *ast.CommentGroup
	lineComment *ast.CommentGroup

	// pendingMeta holds a `[k=v, …]` metadata block parsed just before a
	// doc-commentable declaration or member; the element parser consumes it via
	// takeMeta and attaches it to the node's Meta field.
	pendingMeta *node.KeyValueArrayLit
}

// NewParser creates a Parser.
func NewParser(file *source.File, trace io.Writer) *Parser {
	return NewParserWithOptions(file, &ParserOptions{Trace: trace}, nil)
}

type ParserOptions struct {
	Trace io.Writer
	Mode  Mode
}

// NewParserWithOptions creates a Parser with parser mode flags.
func NewParserWithOptions(
	file *source.File,
	opts *ParserOptions,
	scannerOptions *ScannerOptions,
) *Parser {
	if opts == nil {
		opts = &ParserOptions{}
	}

	if scannerOptions == nil {
		scannerOptions = &ScannerOptions{}
	}
	// Ensure the scanner mode carries the flags the parser mode implies, even when
	// the caller pre-set an explicit scanner mode (e.g. ScanMixed). Only ADD flags,
	// never remove — a caller's explicit modes are preserved. Previously these were
	// applied only when scannerOptions.Mode == 0, so a caller that set ScanMixed by
	// hand silently lost ScanComments, and `/** … **/` doc comments inside
	// `{% … %}` islands were dropped (doc panel showed no docs for .gadt).
	if opts.Mode.Has(ParseComments) {
		scannerOptions.Mode.Set(ScanComments)
	}
	if opts.Mode.Has(ParseFloatAsDecimal) {
		scannerOptions.Mode.Set(ScanFloatAsDecimal)
	}
	if opts.Mode.Has(ParseMixed) {
		scannerOptions.Mode.Set(ScanMixed)
	}
	if opts.Mode.Has(ParseConfigDisabled) {
		scannerOptions.Mode.Set(ScanConfigDisabled)
	}
	if opts.Mode.Has(ParseMixedExprAsValue) {
		scannerOptions.Mode.Set(ScanMixedExprAsValue)
	}
	return NewParserWithScanner(NewScanner(file, scannerOptions), opts)
}

// NewParserWithScanner creates a Parser with parser mode flags.
func NewParserWithScanner(
	scanner ScannerInterface,
	opts *ParserOptions,
) *Parser {
	p := &Parser{
		Scanner:    scanner,
		File:       scanner.SourceFile(),
		Trace:      opts.Trace != nil,
		TraceOut:   opts.Trace,
		mode:       opts.Mode,
		BlockStart: token.LBrace,
		BlockEnd:   token.RBrace,
		postScan:   func(p *Parser) {},
	}
	p.ParseStmtHandler = p.DefaultParseStmt
	var m ScanMode
	if opts.Mode.Has(ParseComments) {
		m.Set(ScanComments)
	}
	if opts.Mode.Has(ParseFloatAsDecimal) {
		m.Set(ScanFloatAsDecimal)
	}
	if opts.Mode.Has(ParseMixed) {
		m.Set(ScanMixed)
	}
	if opts.Mode.Has(ParseMixedExprAsValue) {
		m.Set(ScanMixedExprAsValue)
	}
	if opts.Mode.Has(ParseConfigDisabled) {
		m.Set(ScanConfigDisabled)
	}
	if opts.Mode.Has(ParseCharAsString) {
		m.Set(ScanCharAsString)
	}
	scanner.ErrorHandler(func(pos source.FilePos, msg string) {
		p.Errors.Add(pos, msg)
	})
	return p.Next()
}

func ParseFile(pth string, opts *ParserOptions, scannerOpts *ScannerOptions) (file *File, err error) {
	var (
		fileSet = source.NewFileSet()
		script  []byte
		srcFile *source.File
		f       *os.File
	)

	if f, err = os.Open(pth); err != nil {
		return
	}

	defer f.Close()

	if script, err = io.ReadAll(f); err != nil {
		return
	}

	srcFile = fileSet.AddFileData(pth, -1, script)

	p := NewParserWithOptions(srcFile, opts, scannerOpts)
	return p.ParseFile()
}

func (p *Parser) Failed() bool {
	return len(p.Errors) > 0
}

// ParseFile parses the source and returns an AST file unit.
func (p *Parser) ParseFile() (file *File, err error) {
	defer func() {
		if e := recover(); e != nil {
			if _, ok := e.(bailout); !ok {
				panic(e)
			}
		}

		p.Errors.Sort()
		err = p.Errors.Err()
	}()

	if p.Trace {
		defer untracep(tracep(p, "File"))
	}

	if p.Errors.Len() > 0 {
		return nil, p.Errors.Err()
	}

	stmts := p.ParseStmtList()
	p.Expect(token.EOF)
	if p.Errors.Len() > 0 {
		return nil, p.Errors.Err()
	}

	file = &File{
		InputFile: p.File,
		Stmts:     stmts,
		Comments:  p.comments,
	}
	return
}

// ParseFileTolerant parses like ParseFile but always returns the partial AST
// assembled from whatever statements parsed, even when there are errors — the
// errors are still reported via the returned err. Language services use it so
// completion and go-to-definition keep working on mid-edit source (e.g. an
// empty expression slot) instead of getting a nil file. Only a catastrophic
// bailout (too many errors) still yields a nil file.
func (p *Parser) ParseFileTolerant() (file *File, err error) {
	defer func() {
		if e := recover(); e != nil {
			if _, ok := e.(bailout); !ok {
				panic(e)
			}
		}
		p.Errors.Sort()
		err = p.Errors.Err()
	}()

	if p.Trace {
		defer untracep(tracep(p, "File"))
	}

	stmts := p.ParseStmtList()
	p.Expect(token.EOF)
	file = &File{
		InputFile: p.File,
		Stmts:     stmts,
		Comments:  p.comments,
	}
	return
}

// ParseFileH parses the source and returns an AST file unit.
func (p *Parser) ParseFileH(listHandler ParseListHandler) (file *File, err error) {
	defer func() {
		if e := recover(); e != nil {
			if _, ok := e.(bailout); !ok {
				panic(e)
			}
		}

		p.Errors.Sort()
		err = p.Errors.Err()
	}()

	if p.Trace {
		defer untracep(tracep(p, "File"))
	}

	if p.Errors.Len() > 0 {
		return nil, p.Errors.Err()
	}

	stmts, _ := listHandler(0)
	p.Expect(token.EOF)
	if p.Errors.Len() > 0 {
		return nil, p.Errors.Err()
	}

	file = &File{
		InputFile: p.File,
		Stmts:     stmts,
		Comments:  p.comments,
	}
	return
}

func (p *Parser) WrapPostScan(f func(in func(p *Parser)) func(p *Parser)) {
	p.postScan = f(p.postScan)
}

func (p *Parser) ParseExpr() node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "Expression"))
	}

	expr := p.ParseBinaryExpr(token.LowestPrec + 1)

	// ternary conditional expression
	if p.Token.Is(token.Question) {
		return p.ParseCondExpr(expr)
	}
	return expr
}

// orPrec is the precedence of the `or` error-fallback operator. It is the
// lowest binary precedence so `a + b or c` parses as `(a + b) or c`.
const orPrec = token.LowestPrec + 1

func (p *Parser) ParseBinaryExpr(prec1 int) node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "BinaryExpression"))
	}

	x := p.ParseUnaryExpr()

	for {
		// `or` is an error-fallback operator with the lowest precedence
		// (orPrec == 1). It is recognised as the bare identifier "or" in
		// infix position so it stays usable as a normal identifier elsewhere.
		if prec1 <= orPrec && p.Token.Token == token.Ident && p.Token.Literal == "or" {
			orPos := p.Token.Pos
			p.Next()
			y := p.ParseBinaryExpr(orPrec + 1)
			x = &node.OrExpr{Expr: x, Fallback: y, OrPos: orPos}
			continue
		}

		// `a ++ b` / `a -- b` are binary operators, but only when an operand
		// follows; otherwise the `++`/`--` is the postfix `a++` statement form,
		// handled by the caller. Additive precedence, left-associative.
		if p.Token.Token == token.Inc || p.Token.Token == token.Dec {
			const incDecBinPrec = 5
			if prec1 <= incDecBinPrec && tokenStartsOperand(p.Peek().Token) {
				op, pos := p.Token.Token, p.Token.Pos
				p.Next()
				y := p.ParseBinaryExpr(incDecBinPrec + 1)
				x = &node.BinaryExpr{LHS: x, RHS: y, Token: op, TokenPos: pos}
				continue
			}
			return x
		}

		// `in` is the membership operator (`A in B`) inside expressions, but the
		// for-in separator while parsing a for-in header's LHS (noInOp).
		if p.Token.Token == token.In && p.noInOp {
			return x
		}
		if p.Token.Token == token.DotDot && p.noRangeOp {
			return x
		}

		if op, ok := p.peekBroadcastOp(); ok {
			if op.Precedence() < prec1 {
				return x
			}
			x = p.parseBroadcast(x, op)
			continue
		}

		op, prec := p.Token.Token, p.Token.Precedence()
		if prec < prec1 {
			return x
		}

		pos := p.Expect(op)

		var y node.Expr
		if isCastToken(op) && p.Token.Token == token.LBrack {
			// a cast to an array type: `v :: [2]int`, `v ::> [][2]str`
			y = p.parseArrayType()
		} else {
			y = p.ParseBinaryExpr(prec + 1)
		}

		if op == token.Equal || op == token.NotEqual {
			if _, ok := x.(*node.NilLit); ok {
				if op == token.Equal {
					op = token.Null
				} else {
					op = token.NotNull
				}
				x = &node.UnaryExpr{
					Expr:     y,
					Token:    op,
					TokenPos: pos,
				}
				continue
			} else if _, ok := y.(*node.NilLit); ok {
				if op == token.Equal {
					op = token.Null
				} else {
					op = token.NotNull
				}
				x = &node.UnaryExpr{
					Expr:     x,
					Token:    op,
					TokenPos: pos,
				}
				continue
			}
		}

		x = &node.BinaryExpr{
			LHS:      x,
			RHS:      y,
			Token:    op,
			TokenPos: pos,
		}
	}
}

// peekBroadcastOp is the operator of a broadcast `.op` at the current token:
// a `.` right before (no space) an operator applied item by item (`a .+ b`).
func (p *Parser) peekBroadcastOp() (token.Token, bool) {
	if p.Token.Token != token.Period {
		return 0, false
	}
	next := p.Peek()
	if next.Token.IsBroadcastOperator() && next.Pos == p.Token.Pos+1 {
		return next.Token, true
	}
	return 0, false
}

// parseBroadcast parses `.op y` after x: `x .op y`.
func (p *Parser) parseBroadcast(x node.Expr, op token.Token) node.Expr {
	pos := p.Expect(token.Period)
	p.Expect(op)
	return &node.BroadcastExpr{LHS: x, Token: op, TokenPos: pos,
		RHS: p.ParseBinaryExpr(op.Precedence() + 1)}
}

// peekBroadcastCall reports whether the broadcast `.op` at the current token
// is the call form `x.op(y; …)`: a `(` right after the operator. Spaced,
// `x .+ (y)` is the operator on a parenthesized operand.
func (p *Parser) peekBroadcastCall(op token.Token) bool {
	t := p.PeekC(2)
	return len(t) >= 2 && t[1].Token == token.LParen &&
		t[1].Pos == t[0].Pos+source.Pos(len(op.String()))
}

// parseBroadcastCall parses the call form `.op(y; …)` after x: one operand,
// and the named arguments, the options of the operator's handler.
func (p *Parser) parseBroadcastCall(x node.Expr, op token.Token) node.Expr {
	pos := p.Expect(token.Period)
	p.Expect(op)
	args := p.ParseCallArgs(token.LParen, token.RParen)
	e := &node.BroadcastExpr{LHS: x, Token: op, TokenPos: pos, Args: args}
	if len(args.Args.Values) != 1 || args.Args.Var != nil {
		p.Error(args.LParen, "."+op.String()+"(…): one operand expected")
		e.RHS = &node.BadExpr{From: args.LParen, To: args.RParen}
	} else {
		e.RHS = args.Args.Values[0]
	}
	return e
}

// isCastToken reports whether tok is a cast, whose right side is a type:
// `::`, `:>`, `::>`.
func isCastToken(tok token.Token) bool {
	return tok == token.DoubleColon || tok == token.ColonGreater || tok == token.DoubleColonGreater
}

// tokenStartsOperand reports whether tok can begin an operand expression. It is
// used to tell the binary `a ++ b` form from the postfix `a++` statement.
func tokenStartsOperand(tok token.Token) bool {
	switch tok {
	case token.Ident, token.Int, token.Uint, token.Float, token.Decimal,
		token.Char, token.String, token.RawString, token.RawHeredoc, token.Heredoc,
		token.CodeStr, token.Symbol,
		token.True, token.False, token.Nil, token.Yes, token.No,
		// note: `{` (LBrace) is intentionally excluded so `i++ {` (e.g. a for
		// loop body) stays postfix rather than `i ++ {dict}`.
		token.LParen, token.LBrack,
		token.Add, token.Sub, token.Not, token.Xor, token.And, token.Inc, token.Dec,
		token.Func, token.Method, token.Prop, token.Class, token.Enum, token.Interface, token.Import, token.Embed,
		token.Throw, token.Return, token.Match, token.Raw, token.InterpolatedString,
		token.Callee, token.Args, token.NamedArgs,
		token.StdIn, token.StdOut, token.StdErr,
		token.DotName, token.DotFile, token.IsMain, token.Module, token.Globals,
		token.Mod, token.Files:
		return true
	}
	return false
}

func (p *Parser) ParseCondExpr(cond node.Expr) node.Expr {
	questionPos := p.Expect(token.Question)
	trueExpr := p.ParseExpr()
	falseExpr := trueExpr
	colonPos := questionPos

	if p.Token.Token == token.Colon {
		colonPos = p.Expect(token.Colon)
		falseExpr = p.ParseExpr()
	}

	return &node.CondExpr{
		Cond:        cond,
		True:        trueExpr,
		False:       falseExpr,
		QuestionPos: questionPos,
		ColonPos:    colonPos,
	}
}

func (p *Parser) ParseUnaryExpr() node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "UnaryExpression"))
	}

	switch p.Token.Token {
	case token.Add, token.Sub, token.Not, token.Xor, token.Inc, token.Dec:
		pos, op := p.Token.Pos, p.Token.Token
		p.Next()
		x := p.ParseUnaryExpr()
		return &node.UnaryExpr{
			Token:    op,
			TokenPos: pos,
			Expr:     x,
		}
	case token.And:
		pos := p.Expect(token.And)
		expr := p.ParsePrimaryExpr()
		return &node.Ptr{TokenPos: pos, Expr: expr}
	}
	return p.ParsePrimaryExpr()
}

func (p *Parser) ParsePrimaryExpr() node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "PrimaryExpression"))
	}

	x := p.ParseOperand()

	switch t := x.(type) {
	case *node.ParenExpr:
		if ti, _ := t.Expr.(*node.TypedIdentExpr); ti != nil {
			if len(ti.Type) > 0 {
				p.Error(ti.Type[0].Pos(), "unexpected COLON")
				return x
			}
			t.Expr = ti.Ident
		}
	}

L:
	for {
		switch p.Token.Token {
		case token.NullishSelector:
			p.Next()

			switch p.Token.Token {
			case token.Ident, token.Else:
				x = p.ParseNullishSelector(x)
			case token.LParen:
				// Nullish call: x?.(args)
				args := p.ParseCallArgs(token.LParen, token.RParen)
				x = &node.NullishCallExpr{Func: x, CallArgs: *args}
			default:
				pos := p.Token.Pos
				p.ErrorExpected(pos, "nullish selector or call")
				p.advance(stmtStart)
				return &node.BadExpr{From: pos, To: p.Token.Pos}
			}
		case token.Period:
			if op, ok := p.peekBroadcastOp(); ok {
				if p.peekBroadcastCall(op) {
					// `x.+(y; nested)`: postfix, as a call
					x = p.parseBroadcastCall(x, op)
					continue
				}
				// `x .+ y`: the broadcast operator, ParseBinaryExpr's
				break L
			}
			p.Next()

			switch p.Token.Token {
			case token.Ident, token.Else:
				x = p.ParseSelector(x)
			default:
				tk := p.Token.Token
				if tk.IsKeyword() {
					x = p.ParseSelector(x)
				} else {
					pos := p.Token.Pos
					p.ErrorExpected(pos, "selector")
					p.advance(stmtStart)
					return &node.BadExpr{From: pos, To: p.Token.Pos}
				}
			}
		case token.LBrack:
			x = p.ParseIndexOrSlice(x)
		case token.LParen:
			paren := p.ParseParemExpr(token.LParen, token.RParen)
			ih := p.inHeader

			// `[T](x T) => x`, `[K, V](k K, v V) => …`: an arrow with type
			// parameters (issue #23)
			if arr, _ := x.(*node.ArrayExpr); arr != nil && !ih && p.Token.Token == token.Lambda {
				if tps := arrayTypeParams(arr); tps != nil {
					c := p.ParseClosureExpr(token.Lambda, paren.ToMultiParenExpr())
					c.TypeParams = tps
					x = c
					continue
				}
			}
			if !ih && (p.Token.Token.Is(token.LBrace, token.Lambda) ||
				p.peekFuncReturnTypeThenBody()) {
				// `name[K, V](…) => …`: a named function with type parameters
				var typeParams []*node.TypedIdentExpr
				if name, tps := indexTypeParams(x); name != nil {
					x, typeParams = name, tps
				}
				if ident, _ := x.(*node.IdentExpr); ident != nil {
					if params, err := paren.ToMultiParenExpr().ToFuncParams(); err == nil {
						f := &node.FuncExpr{
							Type: &node.FuncType{
								FuncHeader: node.FuncHeader{NameExpr: ident, TypeParams: typeParams, Params: params},
							},
						}
						x = f

						f.Type.Return = p.ParseFuncReturnTypes()

						if p.Token.Token.Is(token.LBrace) {
							f.Body = p.ParseBlockStmt()
						} else {
							f.LambdaPos = p.Expect(token.Lambda)
							f.BodyExpr = p.ParseExpr()
						}
					} else {
						p.Error(paren.Pos(), "expected function parameters")
						return &node.BadExpr{From: paren.Pos(), To: p.Token.Pos}
					}
				} else {
					p.Error(x.Pos(), fmt.Sprintf("expected *Ident, but got %T", x))
					return &node.BadExpr{From: paren.Pos(), To: p.Token.Pos}
				}
			} else {
				p.inHeader = false

				args, err := paren.ToMultiParenExpr().ToCallArgs(true)
				if err != nil {
					p.Error(err.Pos(), err.Error())
				}

				x = &node.CallExpr{
					Func:     x,
					CallArgs: *args,
				}

				if p.Token.Token.Is(token.Period) && p.pipes == 1 {
					return x
				}

				p.inHeader = ih
			}
		default:
			break L
		}
	}
	return x
}

// indexTypeParams is the name and the type parameters of `name[K, V]` written
// before a function's parameters; nil when x is anything else.
func indexTypeParams(x node.Expr) (*node.IdentExpr, []*node.TypedIdentExpr) {
	var (
		base node.Expr
		args []node.Expr
	)
	switch t := x.(type) {
	case *node.IndexExpr:
		base, args = t.X, []node.Expr{t.Index}
	case *node.TypeArgsExpr:
		base, args = t.X, t.Args
	default:
		return nil, nil
	}
	name, ok := base.(*node.IdentExpr)
	if !ok {
		return nil, nil
	}
	tps := make([]*node.TypedIdentExpr, len(args))
	for i, a := range args {
		id, ok := a.(*node.IdentExpr)
		if !ok {
			return nil, nil
		}
		tps[i] = &node.TypedIdentExpr{Ident: id}
	}
	return name, tps
}

// arrayTypeParams is the type parameters an array of names written before an
// arrow's parameters is (`[K, V]`); nil when it is anything else.
func arrayTypeParams(arr *node.ArrayExpr) (tps []*node.TypedIdentExpr) {
	if len(arr.Elements) == 0 {
		return nil
	}
	for _, e := range arr.Elements {
		id, ok := e.(*node.IdentExpr)
		if !ok {
			return nil
		}
		tps = append(tps, &node.TypedIdentExpr{Ident: id})
	}
	return
}

func (p *Parser) ParseCall(x node.Expr) *node.CallExpr {
	if p.Trace {
		defer untracep(tracep(p, "Call"))
	}

	return &node.CallExpr{
		Func:     x,
		CallArgs: *p.ParseCallArgs(token.LParen, token.RParen),
	}
}

func (p *Parser) ParsePipe(x node.Expr) node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "Pipe"))
	}
	name := p.ParseIdent()
	call := p.ParseCall(name)
	call.Args.Values = append([]node.Expr{x}, call.Args.Values...)
	if p.Token.Token == token.Period {
		p.Next()
		y := p.ParseSelector(call)
		return y
	}
	return call
}

func (p *Parser) CallArgsOf(lparen, rparen source.Pos, exprs ...node.Expr) (params *node.CallArgs) {
	params = &node.CallArgs{
		LParen: lparen,
		RParen: rparen,
	}

	var (
		i int
		n node.Expr
	)

exps:
	for _, n = range exprs {
		switch t := n.(type) {
		case *node.ArgVarLit:
			params.Args.Var = t
		case *node.KeyValuePairLit, *node.NamedArgVarLit:
			break exps
		default:
			params.Args.Values = append(params.Args.Values, t)
		}
		i++
	}

	if i < len(exprs) {
	nexps:
		for _, n = range exprs[i:] {
			switch t := n.(type) {
			case *node.KeyValuePairLit:
				switch t2 := t.Key.(type) {
				case *node.IdentExpr:
					params.NamedArgs.Names = append(params.NamedArgs.Names, &node.NamedArgExpr{Ident: t2})
				case *node.StrLit:
					params.NamedArgs.Names = append(params.NamedArgs.Names, &node.NamedArgExpr{Lit: t2})
				default:
					p.ErrorExpected(t2.Pos(), "expected Ident | StrLit")
					return
				}
				params.NamedArgs.Values = append(params.NamedArgs.Values, t.Value)
			case *node.NamedArgVarLit:
				e := &node.NamedArgExpr{Var: true}
				if ident, _ := t.Value.(*node.IdentExpr); ident != nil {
					e.Ident = ident
				} else {
					e.Exp = t.Value
				}
				params.NamedArgs.Names = append(params.NamedArgs.Names, e)
				params.NamedArgs.Values = append(params.NamedArgs.Values, nil)
				i++
				break nexps
			default:
				p.ErrorExpected(t.Pos(), "expected KeyValueLit | NamedArgVarLit")
				return
			}
			i++
		}

		if i < len(exprs) {
			p.Error(exprs[i].Pos(), fmt.Sprintf("unexpected expr %s %[1]T", exprs[1]))
		}
	}

	return
}

func (p *Parser) ParseCallArgs(start, end token.Token) *node.CallArgs {
	if p.Trace {
		defer untracep(tracep(p, "CallArgs"))
	}
	args, err := p.ParseParemExpr(start, end).ToMultiParenExpr().ToCallArgs(true)
	if err != nil {
		p.Error(err.Pos(), err.Error())
	}
	return args
}

func (p *Parser) AtComma(context string, follow token.Token) bool {
	if p.Token.Token == token.Comma {
		return true
	}
	if p.Token.Token != follow {
		msg := "missing ','"
		if p.Token.Token == token.Semicolon && p.Token.Literal == "\n" {
			msg += " before newline"
		}
		p.Error(p.Token.Pos, msg+" in "+context)
		return true // "insert" comma and continue
	}
	return false
}

func (p *Parser) AtCommaOrNewLine(context string, follow token.Token) bool {
	if p.Token.Token == token.Comma {
		return true
	}

	if p.Token.IsSpace() {
		return true
	}

	if p.Token.Token != follow {
		msg := "missing ',' or new line"
		p.Error(p.Token.Pos, msg+" in "+context)
		return true // "insert" comma and continue
	}
	return false
}

func (p *Parser) ParseIndexExpr(x node.Expr) *node.IndexExpr {
	if p.Trace {
		defer untracep(tracep(p, "Index"))
	}

	lbrack := p.Expect(token.LBrack)
	p.ExprLevel++

	index := p.ParseExpr()
	p.ExprLevel--
	rbrack := p.Expect(token.RBrack)
	return &node.IndexExpr{
		X:      x,
		LBrack: lbrack,
		RBrack: rbrack,
		Index:  index,
	}
}

// parseIndexOrTypeArgs parses `x[i]` — an index —, or `x[A, B]`: several are a
// generic's type arguments (TypeArgsExpr). One, `Box[int]`, is an index the
// compiler reads as type arguments when x names a generic.
func (p *Parser) parseIndexOrTypeArgs(x node.Expr) node.Expr {
	lbrack := p.Expect(token.LBrack)
	p.ExprLevel++
	first := p.ParseExpr()
	if p.Token.Token != token.Comma {
		p.ExprLevel--
		return &node.IndexExpr{X: x, LBrack: lbrack, Index: first, RBrack: p.Expect(token.RBrack)}
	}
	args := []node.Expr{first}
	for p.Token.Token == token.Comma {
		p.Next()
		p.SkipSpace()
		args = append(args, p.ParseExpr())
	}
	p.ExprLevel--
	return &node.TypeArgsExpr{X: x, LBrack: lbrack, Args: args, RBrack: p.Expect(token.RBrack)}
}

func (p *Parser) ParseIndexOrSlice(x node.Expr) node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "IndexOrSlice"))
	}

	lbrack := p.Expect(token.LBrack)
	p.ExprLevel++
	p.indexDepth++
	defer func() { p.indexDepth-- }()

	var index [2]node.Expr
	if p.Token.Token != token.Colon {
		index[0] = p.ParseExpr()
	}
	// `Pair[str, int]`: several indexes are a generic's type arguments
	if p.Token.Token == token.Comma && index[0] != nil {
		args := []node.Expr{index[0]}
		for p.Token.Token == token.Comma {
			p.Next()
			p.SkipSpace()
			args = append(args, p.ParseExpr())
		}
		p.ExprLevel--
		return &node.TypeArgsExpr{X: x, LBrack: lbrack, Args: args, RBrack: p.Expect(token.RBrack)}
	}
	numColons := 0
	if p.Token.Token == token.Colon {
		numColons++
		p.Next()

		if p.Token.Token != token.RBrack && p.Token.Token != token.EOF {
			index[1] = p.ParseExpr()
		}
	}

	p.ExprLevel--
	rbrack := p.Expect(token.RBrack)

	if numColons > 0 {
		// slice expression
		return &node.SliceExpr{
			Expr:   x,
			LBrack: lbrack,
			RBrack: rbrack,
			Low:    index[0],
			High:   index[1],
		}
	}
	return &node.IndexExpr{
		X:      x,
		LBrack: lbrack,
		RBrack: rbrack,
		Index:  index[0],
	}
}

func (p *Parser) ParseSelectorNode(x node.Expr) (expr, sel node.Expr) {
	switch p.Token.Token {
	case token.Else:
		name := p.Token.Token.String()
		sel = node.Str(name, p.Token.Pos)
		p.Next()
	default:
		if tk := p.Token.Token; tk.IsKeyword() {
			sel = node.BareStr(tk.String(), p.Token.Pos)
			p.Next()
		} else {
			ident := p.ParseIdent()
			sel = node.BareStr(ident.Name, ident.NamePos)
		}
	}
	expr = x
	return
}

func (p *Parser) ParseSimpleSelector(x node.Expr) (sel *node.SelectorExpr) {
	if p.Trace {
		defer untracep(tracep(p, "SimpleSelector"))
	}

	var s node.Expr
	x, s = p.ParseSimpleSelectorNode(x)
	return &node.SelectorExpr{X: x, Sel: s}
}

func (p *Parser) ParseSimpleSelectorNode(x node.Expr) (expr, sel node.Expr) {
	switch p.Token.Token {
	case token.LParen:
		lparen := p.Token.Pos
		p.Next()
		sel = p.ParseExpr()
		rparen := p.Expect(token.RParen)
		sel = node.EParen(sel, lparen, rparen)
	default:
		ident := p.ParseIdent()
		sel = node.BareStr(ident.Name, ident.NamePos)
	}
	expr = x
	return
}

func (p *Parser) ParseSelector(x node.Expr) (sel *node.SelectorExpr) {
	if p.Trace {
		defer untracep(tracep(p, "Selector"))
	}

	var s node.Expr
	x, s = p.ParseSelectorNode(x)
	return &node.SelectorExpr{X: x, Sel: s}
}

func (p *Parser) ParseNullishSelector(x node.Expr) (sel node.Expr) {
	if p.Trace {
		defer untracep(tracep(p, "NullishSelector"))
	}

	x, sel = p.ParseSelectorNode(x)
	return &node.NullishSelectorExpr{Expr: x, Sel: sel}
}

// ParseBytesLit parses the underlying string literal of a b"..."/h"..." bytes
// literal and wraps it in a *node.BytesLit. The current token is the string
// literal token carrying the bytes prefix data.
func (p *Parser) ParseBytesLit(prefix node.BytesLitPrefix) node.Expr {
	pos := p.Token.Pos
	var str node.Expr
	switch p.Token.Token {
	case token.String:
		str = p.ParseStrLit()
	case token.RawString:
		str = p.ParseRawStrLit()
	case token.Heredoc:
		str = p.ParseHeredocLit()
	case token.RawHeredoc:
		str = p.ParseRawHeredocLit()
	default:
		p.ErrorExpected(pos, "string literal")
		p.advance(stmtStart)
		return &node.BadExpr{From: pos, To: p.Token.Pos}
	}
	return &node.BytesLit{Prefix: prefix, PrefixPos: pos, Str: str}
}

func (p *Parser) ParseDurationLit() node.Expr {
	x := &node.DurationLit{PrefixPos: p.Token.Pos, Body: p.Token.Literal}
	p.Next()
	return x
}

func (p *Parser) ParseDateTimeLit(suffix string) node.Expr {
	x := &node.DateTimeLit{
		ValuePos: p.Token.Pos,
		Body:     p.Token.Literal,
	}
	switch suffix {
	case "D":
		x.Kind = node.CalendarDateLitKind
	case "DT":
		x.Kind = node.CalendarDateTimeLitKind
	case "":
		x.Kind, x.NoSuffix = node.CalendarDateTimeLitKind, true
	case "U":
		x.Kind = node.UnixTimeLitKind
	default:
		x.Kind = node.TimeLitKind
		if strings.Contains(x.Body, ":") && !strings.ContainsAny(x.Body, "-T") {
			// a clock: `10:30T`
			x.Kind = node.TimeOfDayLitKind
		}
	}
	p.Next()
	return x
}

func (p *Parser) ParseStrLit() *node.StrLit {
	x := &node.StrLit{
		ValuePos: p.Token.Pos,
		Literal:  p.Token.Literal,
	}
	p.Next()
	return x
}

func (p *Parser) ParseSymbolLit() *node.SymbolLit {
	x := &node.SymbolLit{
		Lit: p.Token.TokenLit,
	}
	p.Next()
	return x
}

func (p *Parser) ParseIntLit() *node.IntLit {
	v, _ := strconv.ParseInt(p.Token.Literal, 0, 64)
	x := &node.IntLit{
		Value:    v,
		ValuePos: p.Token.Pos,
		Literal:  p.Token.Literal,
	}
	p.Next()
	return x
}

func (p *Parser) ParseUintLit() *node.UintLit {
	v, _ := strconv.ParseUint(strings.TrimSuffix(p.Token.Literal, "u"), 0, 64)
	x := &node.UintLit{
		Value:    v,
		ValuePos: p.Token.Pos,
		Literal:  p.Token.Literal,
	}
	p.Next()
	return x
}

func (p *Parser) ParseFloatLit() *node.FloatLit {
	v, _ := strconv.ParseFloat(p.Token.Literal, 64)
	x := &node.FloatLit{
		Value:    v,
		ValuePos: p.Token.Pos,
		Literal:  p.Token.Literal,
	}
	p.Next()
	return x
}

func (p *Parser) ParseDecimalLit() *node.DecimalLit {
	v, err := decimal.NewFromString(strings.TrimSuffix(p.Token.Literal, "d"))
	if err != nil {
		p.Error(p.Token.Pos, err.Error())
	}
	x := &node.DecimalLit{
		Value:    v,
		ValuePos: p.Token.Pos,
		Literal:  p.Token.Literal,
	}
	p.Next()
	return x
}
func (p *Parser) ParseBoolLit() *node.BoolLit {
	x := &node.BoolLit{
		Value:    p.Token.Token == token.True,
		ValuePos: p.Token.Pos,
		Literal:  p.Token.Literal,
	}
	p.Next()
	return x
}

func (p *Parser) ParseFlagLit() *node.FlagLit {
	x := &node.FlagLit{
		Value:    p.Token.Token == token.Yes,
		ValuePos: p.Token.Pos,
		Literal:  p.Token.Literal,
	}
	p.Next()
	return x
}

func (p *Parser) ParseLiteral() node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "Operand"))
	}
	if prefix, ok := p.Token.GetOk(bytesLitPrefixKey); ok {
		return p.ParseBytesLit(node.BytesLitPrefix(prefix.(string)))
	}
	if p.Token.Flag(durationLitKey) {
		return p.ParseDurationLit()
	}
	if suffix, ok := p.Token.GetOk(dateTimeLitKey); ok {
		return p.ParseDateTimeLit(suffix.(string))
	}
	switch p.Token.Token {
	case token.Nil:
		x := &node.NilLit{TokenPos: p.Token.Pos}
		p.Next()
		return x
	case token.Ident:
		// `env` is a contextual keyword: as a standalone operand it yields the
		// VM environment table. As a member name (`x.env`) it is parsed by the
		// selector path, not here, so `x.env` stays an ordinary field.
		if p.Token.Literal == "env" {
			x := &node.EnvLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		}
		return p.ParseIdent()
	case token.Int:
		return p.ParseIntLit()
	case token.Uint:
		return p.ParseUintLit()
	case token.Float:
		return p.ParseFloatLit()
	case token.Decimal:
		return p.ParseDecimalLit()
	case token.Char:
		return p.ParseCharLit()
	case token.String:
		return p.ParseStrLit()
	case token.Regex:
		x := &node.RegexLit{ValuePos: p.Token.Pos, Literal: p.Token.Literal}
		p.Next()
		return x
	case token.RawString:
		return p.ParseRawStrLit()
	case token.Symbol:
		return p.ParseSymbolLit()
	case token.True, token.False:
		return p.ParseBoolLit()
	case token.Yes, token.No:
		return p.ParseFlagLit()
	case token.RawHeredoc:
		return p.ParseRawHeredocLit()
	case token.Heredoc:
		return p.ParseHeredocLit()
	case token.CodeStr:
		return p.ParseCodeStrLit()
	default:
		pos := p.Token.Pos
		p.ErrorExpected(pos, "literal value")
		p.advance(stmtStart)
		return &node.BadExpr{From: pos, To: p.Token.Pos}
	}
}

func (p *Parser) ParsePrimitiveOperand() node.Expr {
	if isPrimiteValue(p.Token.Token) {
		return p.ParseLiteral()
	} else {
		switch p.Token.Token {
		case token.Nil:
			x := &node.NilLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		case token.Callee:
			x := &node.CalleeKeywordExpr{TokenPos: p.Token.Pos, Literal: p.Token.Literal}
			p.Next()
			return x
		case token.Args:
			x := &node.ArgsKeywordExpr{TokenPos: p.Token.Pos, Literal: p.Token.Literal}
			p.Next()
			return x
		case token.NamedArgs:
			x := &node.NamedArgsKeywordExpr{TokenPos: p.Token.Pos, Literal: p.Token.Literal}
			p.Next()
			return x
		case token.StdIn:
			x := &node.StdInLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		case token.StdOut:
			x := &node.StdOutLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		case token.StdErr:
			x := &node.StdErrLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		case token.DotName:
			x := &node.DotFileNameLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		case token.DotFile:
			x := &node.DotFileLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		case token.IsMain:
			x := &node.IsMainLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		case token.Module:
			x := &node.ModuleLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		case token.Globals:
			x := &node.GlobalsLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		case token.Mod:
			x := &node.ModLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		case token.Files:
			x := &node.FilesLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		}
	}

	pos := p.Token.Pos
	p.ErrorExpected(pos, "primitive operand")
	p.advance(stmtStart)
	return &node.BadExpr{From: pos, To: p.Token.Pos}
}

func (p *Parser) ParseOperand() node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "Operand"))
	}

	// `end` in an index's brackets — scanned as a `}` (the `begin … end`
	// block) — is the last index: `a[end]`, `a[end-1]`, `a[2:end]`.
	if p.indexDepth > 0 && p.Token.Token == token.RBrace && p.Token.Literal == "end" {
		pos := p.Token.Pos
		p.Next()
		return &node.IndexEndExpr{TokenPos: pos}
	}

	// Contextual `type` keyword: `type <T1|T2|…>` is a first-class type-union
	// value. `type` is otherwise an ordinary identifier (a `.type` selector, a
	// `type=` named argument, `type := …`), so it is only special when immediately
	// followed by the `<` that opens the union.
	if p.Token.Token == token.Ident && p.Token.Literal == "type" && p.Peek().Token == token.Less {
		return p.parseTypeUnionExpr()
	}
	// `type dict[K, V]`, `type NAME dict[K, V]` — a typed dict type as a value
	// (issue #19)
	if p.Token.Token == token.Ident && p.Token.Literal == "type" && (p.isTypedDictStart(false) || p.isTypedDictStart(true)) {
		return p.parseTypedDictType()
	}
	// `type []int`, `type [2..3][2]str` — an array type as a value. The space
	// tells it from indexing a variable named type (`type[0]`).
	if p.Token.Token == token.Ident && p.Token.Literal == "type" && p.Peek().Token == token.LBrack &&
		p.Peek().Pos > p.Token.Pos+source.Pos(len("type")) {
		typePos := p.Token.Pos
		p.Next() // consume `type`
		e := p.parseArrayType()
		if at, ok := e.(*node.ArrayTypeExpr); ok {
			at.TypePos = typePos
		}
		return e
	}
	// `class { … }` / `mixin { … }` / `interface { … }` / `type { … }` — anonymous
	// type literals. These are contextual keywords: only the immediate `{` (or `[`
	// for interface's array form) makes them a literal; otherwise the bare word is
	// an ordinary identifier value.
	if p.Token.Token == token.Ident {
		// interface may be named/array as a value (`interface Shape { … }`,
		// `interface P [] { … }`), so it uses the fuller start check.
		if p.Token.Literal == "interface" {
			if p.isInterfaceDeclStart() {
				return p.ParseInterfaceExpr()
			}
		} else if p.Token.Literal == "contract" && (p.isContractExprStart() || p.isContractDeclStart()) {
			// `contract { … }` — an anonymous contract — or a named one as a value
			return p.parseContractExpr(p.isContractDeclStart())
		} else if p.Peek().Token == token.LBrace {
			switch p.Token.Literal {
			case "class":
				return p.ParseClassExpr()
			case "mixin":
				return p.ParseMixinExpr()
			case "type":
				return p.ParseStaticTypeExpr()
			}
		}
	}

	if isPrimiteValue(p.Token.Token) {
		return p.ParseLiteral()
	} else {
		switch p.Token.Token {
		case token.StdIn:
			x := &node.StdInLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		case token.StdOut:
			x := &node.StdOutLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		case token.StdErr:
			x := &node.StdErrLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		case token.DotName:
			x := &node.DotFileNameLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		case token.DotFile:
			x := &node.DotFileLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		case token.IsMain:
			x := &node.IsMainLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		case token.Module:
			x := &node.ModuleLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		case token.Globals:
			x := &node.GlobalsLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		case token.Mod:
			x := &node.ModLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		case token.Files:
			x := &node.FilesLit{TokenPos: p.Token.Pos}
			p.Next()
			return x
		case token.Callee:
			x := &node.CalleeKeywordExpr{TokenPos: p.Token.Pos, Literal: p.Token.Literal}
			p.Next()
			return x
		case token.Args:
			x := &node.ArgsKeywordExpr{TokenPos: p.Token.Pos, Literal: p.Token.Literal}
			p.Next()
			return x
		case token.NamedArgs:
			x := &node.NamedArgsKeywordExpr{TokenPos: p.Token.Pos, Literal: p.Token.Literal}
			p.Next()
			return x
		case token.Import:
			return p.ParseImportExpr()
		case token.Embed:
			return p.ParseEmbedExpr()
		case token.LParen:
			if p.Peek().Token == token.Assign {
				return p.ParseComputedExpr()
			}
			return p.ParseParenOrClosure(token.LParen, token.RParen)
		case token.LBrack: // array literal
			return p.ParseArrayLitOrKeyValue()
		case token.LBrace: // dict literal
			return p.ParseDictLit()
		case token.Func, token.Method: // function literal
			// `met <header>` is the single-method MethodInterface shortcut, e.g.
			// `met<(v)>` == `meti { (_ v) }` (but rendered as `met<…>`).
			if p.Token.Token == token.Method && p.Peek().Token == token.Less {
				return p.parseMetShortcut()
			}
			return p.ParseFuncExpr()
		case token.Prop: // property literal
			return p.ParsePropExpr()
		case token.Enum: // enum literal
			return p.ParseEnumExpr()
		case token.Less: // func-header value: `<()>`, `<(v int) <x int>>`
			return p.ParseFuncHeaderExpr()
		case token.Meti: // method interface: `meti { () }`
			return p.ParseMethodInterfaceExpr()
		case token.Throw:
			return p.ParseThrowExpr()
		case token.Return:
			return p.ParseReturnExpr()
		case token.Match:
			return p.ParseMatchExpr()
		case token.With:
			return p.ParseWithExpr()
		case token.Raw:
			pos := p.Token.Pos
			p.Next()
			return &node.ToRaw{
				TokenPos: pos,
				Expr:     p.ParsePrimaryExpr(),
			}
		case token.InterpolatedString:
			pos := p.Token.Pos
			p.Next()
			switch p.Token.Token {
			case token.String, token.RawString, token.RawHeredoc, token.Heredoc, token.Symbol:
				return &node.InterpolatedStringLit{
					TokenPos: pos,
					Value:    p.ParseOperand(),
				}
			}
		}
	}

	pos := p.Token.Pos
	p.ErrorExpected(pos, "operand")
	p.advance(stmtStart)
	return &node.BadExpr{From: pos, To: p.Token.Pos}
}

func (p *Parser) ParseImportExpr() node.Expr {
	pos := p.Token.Pos
	ident := node.EIdent(p.Token.Token.String(), pos)
	p.Next()

	var (
		c     = p.ParseCall(ident)
		valid = len(c.Args.Values) >= 1
	)

	if valid {
		_, valid = c.Args.Values[0].(*node.StrLit)
	}

	if !valid {
		p.ErrorExpected(p.Token.Pos, "module name")
		p.advance(stmtStart)
		return &node.BadExpr{From: pos, To: p.Token.Pos}
	}

	return &node.ImportExpr{CallExpr: *c}
}

func (p *Parser) ParseEmbedExpr() node.Expr {
	pos := p.Token.Pos
	p.Next()

	parem := p.ParseParemExpr(token.LParen, token.RParen)
	args, err := parem.ToMultiParenExpr().ToCallArgs(true)

	if err != nil {
		p.Error(parem.Pos(), err.Error())
		return &node.BadExpr{From: parem.Pos(), To: parem.End()}
	}

	var pth node.Expr

	if len(args.Args.Values) == 1 && args.Args.Var == nil {
		switch t := args.Args.Values[0].(type) {
		case *node.StrLit, *node.SymbolLit:
			pth = t
		}
	}

	if pth == nil {
		p.Error(parem.Pos(), "expected single str|symbol param as path")
		return &node.BadExpr{From: parem.Pos(), To: parem.End()}
	}

	for i, name := range args.NamedArgs.Names {
		if name.Ident == nil || name.Var {
			e := name.Expr()
			p.Error(e.Pos(), "expected ident non var named param")
			return &node.BadExpr{From: e.Pos(), To: e.End()}
		} else {
			switch name.Ident.Name {
			case "sources", "includes", "excludes", "includes_re", "excludes_re":
				var (
					value    = args.NamedArgs.Values[i]
					valueArr *node.ArrayExpr
				)

				if value != nil {
					valueArr, _ = value.(*node.ArrayExpr)
				}

				if valueArr == nil {
					p.Error(name.Ident.Pos(), "expected array value")
					return &node.BadExpr{From: name.Ident.Pos(), To: name.Ident.End()}
				}

				for _, el := range valueArr.Elements {
					switch t := el.(type) {
					case *node.StrLit, *node.SymbolLit:
					default:
						p.Error(parem.Pos(), "expected single str|symbol")
						return &node.BadExpr{From: t.Pos(), To: t.End()}
					}
				}
			case "tree":
				if v := args.NamedArgs.Values[i]; v != nil {
					p.Error(v.Pos(), "unexpected")
					return &node.BadExpr{From: v.Pos(), To: v.End()}
				}
			case "config_file":
				if v := args.NamedArgs.Values[i]; v != nil {
					switch v.(type) {
					case *node.StrLit, *node.SymbolLit:
					default:
						p.Error(v.Pos(), "expected single str|symbol")
						return &node.BadExpr{From: v.Pos(), To: v.End()}
					}
				} else {
					p.Error(name.Ident.Pos(), "expected value")
					return &node.BadExpr{From: name.Ident.Pos(), To: name.Ident.End()}
				}
			default:
				p.Error(name.Ident.Pos(), "expected only sources|includes|excludes|includes_re|excludes_re|config_file|tree")
				return &node.BadExpr{From: name.Ident.Pos(), To: name.Ident.End()}
			}
		}
	}

	return &node.EmbedExpr{
		Args:     *args,
		Token:    token.Embed,
		TokenPos: pos,
	}
}

func (p *Parser) ParseClosureExpr(lambdaToken token.Token, paren *node.MultiParenExpr) *node.ClosureExpr {
	if p.Trace {
		defer untracep(tracep(p, "ClosureExpr"))
	}

	lambda := p.Expect(lambdaToken)

	var body node.Expr
	if p.Token.Token.IsBlockStart() {
		body = &node.BlockExpr{BlockStmt: p.ParseBlockStmt()}
	} else {
		body = p.ParseExpr()
	}

	var params, err = paren.ToFuncParams()
	if err != nil {
		p.Error(err.Pos(), err.Error())
	}

	return &node.ClosureExpr{
		Lambda: node.Token{
			Pos:   lambda,
			Token: lambdaToken,
		},
		Params: params,
		Body:   body,
	}
}

func (p *Parser) ParseParenOrClosure(lparenToken, rparenToken token.Token) node.Expr {
	paren := p.ParseParemExpr(lparenToken, rparenToken)
	if p.Failed() {
		return paren
	}
	switch p.Token.Token {
	case token.Lambda:
		return p.ParseClosureExpr(p.Token.Token, paren.ToMultiParenExpr())
	case token.Less:
		// "(params) <ret> => body" closure vs. the "(expr) < x" comparison.
		if p.peekFuncReturnTypeThen(token.Lambda) {
			returnTypes := p.ParseFuncReturnTypes()
			c := p.ParseClosureExpr(token.Lambda, paren.ToMultiParenExpr())
			c.Return = returnTypes
			return c
		}
	}
	return paren
}

func (p *Parser) ParseSingleParemExpr(lparen, rparen token.Token) node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "SingleParemExpr"))
	}

	n := p.ParseParemExpr(lparen, rparen)

	if paren, _ := n.(*node.ParenExpr); paren == nil && p.Errors.Len() == 0 {
		p.ErrorExpectedExpr(&node.ParenExpr{}, n)
		return n
	} else {
		return paren
	}
}

func (p *Parser) ParseParemExpr(lparenToken, rparenToken token.Token) node.ToMultiParenConverter {
	if p.Trace {
		defer untracep(tracep(p, "ParemExpr"))
	}

	// A parenthesized sub-expression is a fresh context: `in` is the membership
	// operator again (so `for (x in y)` is a for-cond, not a for-in).
	noInOp := p.noInOp
	p.noInOp = false
	defer func() { p.noInOp = noInOp }()

	var (
		lparen = p.Token.Pos
		end    = rparenToken
	)

	switch p.Token.Token {
	case lparenToken:
	default:
		p.ErrorExpected(lparen, "'"+lparenToken.String()+"'")
		return &node.ParenExpr{}
	}

	p.Next()

	var (
		exprs, nexprs node.Exprs
		expr          node.Expr
		multi         bool
		rparen        source.Pos
	)

	switch p.Token.Token {
	case token.Semicolon:
		if p.Token.IsSemi() {
			return p.ParseKeyValueArrayLit(lparen)
		}
	case token.Comma:
		multi = true
		p.Next()
		if p.Token.IsSemi() {
			kv := p.ParseKeyValueArrayLit(lparen)
			rparen = kv.RParen
			nexprs = kv.Elements
			goto done
		}
	case token.MixedCodeEnd:
		mte := &node.MixedTextExpr{
			StartLit: ast.Literal{Value: p.Token.Literal, Pos: p.Token.Pos},
		}
		p.Next()
		stmt := p.ParseMixedTextStmt()
		p.ExprLevel++
		mcs := p.ExpectToken(token.MixedCodeStart)
		mte.EndLit = ast.Literal{Value: mcs.Literal, Pos: mcs.Pos}
		mte.Stmt = *stmt
		p.ExprLevel--
		p.ExpectToken(token.RParen)
		return &node.ParenExpr{
			LParen: node.Token{Token: lparenToken, Pos: lparen},
			RParen: node.Token{Token: rparenToken, Pos: rparen},
			Expr:   mte,
		}
	}

	p.SkipSpace()

	for {
		// Skip blank lines / newlines that separate items so a comma may be
		// followed by a newline (`(a,\nb)`) and items may be newline-separated.
		p.SkipSpace()
		if p.Token.Token == end || p.Token.Token == token.EOF {
			break
		}
		// A `;` (after newline-separated positionals) starts the named section.
		if p.Token.Token == token.Semicolon && p.Token.IsSemi() {
			kv := p.ParseKeyValueArrayLit(0)
			rparen = kv.RParen
			nexprs = kv.Elements
			goto done
		}
		var (
			pos = p.Token.Pos
			mul bool
		)

		// `**rest` in the positional section: a destructuring rest target.
		if p.Token.Token == token.Pow {
			p.Next()
			p.SkipSpace()
			p.ExprLevel++
			exprs = append(exprs, &node.NamedArgVarLit{TokenPos: pos, Value: p.ParseExpr()})
			p.ExprLevel--
			p.SkipSpace()
			if p.Token.Token == token.Comma {
				p.Next()
				continue
			} else if p.Token.Token == token.Semicolon {
				if p.Token.IsSemi() {
					kv := p.ParseKeyValueArrayLit(0)
					rparen = kv.RParen
					nexprs = kv.Elements
					goto done
				}
				p.Next()
				continue
			}
			break
		}

		switch p.Token.Token {
		case token.Mul:
			mul = true
			p.Next()
			p.SkipSpace()
		}

		// A structural type (`xs []int`, `cb <(x int)>`) must be recognized
		// BEFORE the expression parser reads its `[` as an index or its `<` as
		// a comparison; every other type is found after the ident, below.
		// `(type []int)` is the array type as a value, not a param named type
		if p.peekNullableParam() {
			// `x? T`: a param that takes nil too
			ident := p.ParseIdent()
			p.Next() // `?`
			p.SkipSpace()
			expr = &node.TypedIdentExpr{Ident: ident, Type: p.ParseTypes(), Nullable: true}
		} else if p.Token.Token == token.Ident && p.Token.Literal != "type" && p.peekStructuralTypeAfterIdent() {
			ident := p.ParseIdent()
			p.SkipSpace()
			expr = &node.TypedIdentExpr{Ident: ident, Type: p.ParseTypes()}
		} else {
			p.ExprLevel++
			expr = p.ParseExpr()
			p.ExprLevel--
			// Note: the space after the expression is intentionally NOT skipped, so
			// a newline acts as an item separator and a typed param keeps its ident
			// and type on the same line (`a int`, never `a\nint`).

			if ident, _ := expr.(*node.IdentExpr); ident != nil {
				if p.isTypeStart() {
					expr = &node.TypedIdentExpr{
						Ident: ident,
						Type:  p.ParseTypes(),
					}
				}
			}
		}

		if mul {
			expr = &node.ArgVarLit{
				TokenPos: pos,
				Value:    expr,
			}
		}

		exprs = append(exprs, expr)

		// Separator. The type of a typed param was already consumed on the same
		// line. Skip any newlines (remembering one was seen): an explicit `,`
		// or `;` then wins, otherwise a bare newline separates the items, and
		// anything else ends the list.
		sawNewLine := false
		for p.Token.IsSpace() {
			sawNewLine = true
			p.Next()
		}
		switch {
		case p.Token.Token == token.Comma:
			p.Next()
		case p.Token.Token == token.Semicolon && p.Token.IsSemi():
			kv := p.ParseKeyValueArrayLit(0)
			rparen = kv.RParen
			nexprs = kv.Elements
			goto done
		case sawNewLine:
			// a newline-only separator; the next item is parsed by the loop.
		default:
			goto closeParen
		}
	}

closeParen:

	rparen = p.Expect(end)

done:

	if !multi && len(exprs) == 1 && len(nexprs) == 0 &&
		!internal.TSType(exprs[0],
			&node.KeyValuePairLit{},
			&node.ArgVarLit{},
			&node.NamedArgVarLit{}) {

		for {
			if paren, _ := exprs[0].(*node.ParenExpr); paren != nil {
				exprs[0] = paren.Expr
			} else {
				break
			}
		}

		return &node.ParenExpr{
			LParen: node.Token{Token: lparenToken, Pos: lparen},
			RParen: node.Token{Token: rparenToken, Pos: rparen},
			Expr:   exprs[0],
		}
	}
	return &node.MultiParenExpr{
		LParen:             node.Token{Token: lparenToken, Pos: lparen},
		RParen:             node.Token{Token: rparenToken, Pos: rparen},
		PositionalElements: exprs,
		NamedElements:      nexprs,
	}
}

func (p *Parser) ParseComputedExpr() *node.ComputedExpr {
	lparen := p.Expect(token.LParen)
	p.Next()
	stmts := p.ParseStmtList(token.RParen)
	if len(stmts) == 1 {
		if b, _ := stmts[0].(*node.BlockStmt); b != nil {
			stmts = b.Stmts
		}
	}
	return &node.ComputedExpr{
		StartPos: lparen,
		Stmts:    stmts,
		EndPos:   p.Expect(token.RParen),
	}
}

func (p *Parser) ParseCharLit() node.Expr {
	if n := len(p.Token.Literal); n >= 3 {
		code, _, _, err := strconv.UnquoteChar(p.Token.Literal[1:n-1], '\'')
		if err == nil {
			x := &node.CharLit{
				Value:    code,
				ValuePos: p.Token.Pos,
				Literal:  p.Token.Literal,
			}
			p.Next()
			return x
		}
	}

	pos := p.Token.Pos
	p.Error(pos, "illegal char literal")
	p.Next()
	return &node.BadExpr{
		From: pos,
		To:   p.Token.Pos,
	}
}

func (p *Parser) ParseArrayLitOrKeyValue() node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "ArrayLitOrKeyValue"))
	}

	lbrack := p.Expect(token.LBrack)
	p.ExprLevel++

	var (
		elements []node.Expr
	)

	// `[keyword = value]` — a keyword used as a keyvalue key (`[class = 1]`).
	if p.Token.Token.IsKeyword() && p.PeekNoSpace().Token == token.Assign {
		key := p.keywordStrLit()
		p.SkipSpace()
		p.Expect(token.Assign)
		p.SkipSpace()
		expr := &node.KeyValueLit{Key: key, Value: p.ParseExpr()}
		p.Expect(token.RBrack)
		return expr
	}

	// parseElem parses one array element, supporting `*expr` spread/merge.
	parseElem := func() node.Expr {
		if p.Token.Token == token.Mul {
			starPos := p.Token.Pos
			p.Next()
			p.SkipSpace()
			return &node.ArgVarLit{TokenPos: starPos, Value: p.ParseExpr()}
		}
		return p.ParseExpr()
	}

	if p.Token.Token != token.RBrack && p.Token.Token != token.EOF {
		elements = append(elements, parseElem())
		if p.Token.Token == token.Assign {
			p.Next()
			expr := &node.KeyValueLit{
				Key:   elements[0],
				Value: p.ParseExpr(),
			}
			p.Expect(token.RBrack)
			return expr
		}

		// array comprehension: `[elem for x in it if cond ...]` (the `for` may
		// start on a new line after the element).
		if p.atComprehensionFor() {
			clauses := p.parseComprehensionClauses()
			p.ExprLevel--
			rbrack := p.Expect(token.RBrack)
			return &node.ArrayComprehension{
				LBrack:  lbrack,
				Element: elements[0],
				Clauses: clauses,
				RBrack:  rbrack,
			}
		}

		if p.AtCommaOrNewLine("array literal", token.RBrack) {
			p.Next()
		}
	}

	for p.Token.Token != token.RBrack && p.Token.Token != token.EOF {
		elements = append(elements, parseElem())

		if !p.AtCommaOrNewLine("array literal", token.RBrack) {
			break
		}
		p.Next()
	}

	p.ExprLevel--
	rbrack := p.Expect(token.RBrack)
	return &node.ArrayExpr{
		Elements: elements,
		LBrack:   lbrack,
		RBrack:   rbrack,
	}
}

func (p *Parser) ParseFuncStmt() (stmt node.Stmt) {
	if p.Trace {
		defer untracep(tracep(p, "FuncStmt"))
	}

	doc := p.leadComment
	meta := p.takeMeta()
	e := p.ParseFuncExprT(p.ExpectToken(p.Token.Token))
	if meta != nil {
		switch t := e.(type) {
		case *node.FuncExpr:
			t.Meta = meta
		case *node.FuncWithMethodsExpr:
			t.Meta = meta
		}
	}
	if doc != nil {
		switch t := e.(type) {
		case *node.FuncExpr:
			t.Doc = doc
		case *node.FuncWithMethodsExpr:
			t.Doc = doc
		case *node.MethodExpr:
			switch inner := t.Expr.(type) {
			case *node.FuncExpr:
				inner.Doc = doc
			case *node.FuncWithMethodsExpr:
				inner.Doc = doc
			}
		}
	}

	if p.Token.Token.Is(token.LParen) {
		parem := p.ParseParemExpr(token.LParen, token.RParen)
		params, err := parem.ToMultiParenExpr().ToCallArgs(true)
		if err != nil {
			p.Error(parem.Pos(), err.Error())
			e = &node.BadExpr{From: parem.Pos(), To: parem.End()}
		} else {
			e = &node.CallExpr{
				Func:     e,
				CallArgs: *params,
			}
		}
	}

	switch t := e.(type) {
	case *node.FuncExpr:
		return &node.FuncStmt{Func: t}
	case *node.FuncWithMethodsExpr:
		return &node.FuncWithMethodsStmt{FuncWithMethodsExpr: *t}
	}
	return &node.ExprStmt{Expr: e}
}

func (p *Parser) ParseFuncExpr() (e node.Expr) {
	if p.Trace {
		defer untracep(tracep(p, "FuncExpr"))
	}

	switch p.Token.Token {
	case token.Func, token.Method:
		return p.ParseFuncExprT(p.ExpectToken(p.Token.Token))
	default:
		p.ErrorExpectToken(p.Token, token.Func, token.Method)
		return &node.BadExpr{From: p.Token.Pos, To: p.Token.Pos}
	}
}

func (p *Parser) ParseFuncExprT(tok PToken) (e node.Expr) {
	if p.Trace {
		defer untracep(tracep(p, "FuncExprT"))
	}

	defer func() {
		if tok.Token.Is(token.Method) {
			switch t := e.(type) {
			case *node.FuncWithMethodsExpr, *node.FuncExpr:
				e = &node.MethodExpr{Expr: t}
			}
		}
	}()

	var (
		f = &node.FuncType{
			FuncPos: tok.Pos,
		}
		// methodOverride marks `met ~name(…)` / `met ~name { … }`, applying to
		// the single method or, in the block form, to every method.
		methodOverride bool
	)

	defer func() {
		if e == nil {
			e = &node.BadExpr{
				From: f.FuncPos,
				To:   p.Token.Pos,
			}
		}
	}()

	if tok.Is(token.Method) && p.Token.Token == token.Tilde {
		methodOverride = true
		p.Expect(token.Tilde)
	}

	if tok.Is(token.Method) || p.Token.Token == token.Ident {
		f.Token = tok.TokenLit
		f.NameExpr = p.ParseIdent()

		switch p.Token.Token {
		case token.Period:
			f.NameExpr = p.ParseSimpleSelectorExpr(f.NameExpr)
		case token.LBrack:
			// `name[…]` is a type-parameter list when it has the `[IDENT TYPE …]`
			// shape (handled below); otherwise it is an index/selector on the name.
			if !p.peekTypeParamsAfterLBrack() {
				f.NameExpr = p.ParseSimpleSelectorExpr(f.NameExpr)
			}
		case token.LParen, token.LBrace:
		default:
			pos := p.Token.Pos
			p.ExpectLits(token.Period, token.LBrack, token.LParen, token.LBrace)
			return &node.BadExpr{From: pos, To: p.Token.Pos}
		}
	}

	// Optional type parameters, after the name (or after `func` for an anonymous
	// function): `func mySet[T indexable](…)`, `func [T indexable](…)`.
	if p.Token.Token == token.LBrack {
		f.TypeParams = p.parseTypeParams()
	}

	switch p.Token.Token {
	case token.LParen:
		if paren := p.ParseParemExpr(token.LParen, token.RParen); paren != nil && p.Errors.Len() == 0 {
			var err *node.NodeError

			if f.Params, err = paren.ToMultiParenExpr().ToFuncParams(); err != nil {
				p.Error(err.Pos(), err.Error())
			} else {
				f.Return = p.ParseFuncReturnTypes()

				if p.Failed() {
					return
				}

				p.ExprLevel++
				body, lambdaPos, closure := p.ParseBody()
				p.ExprLevel--

				if p.Failed() {
					return
				}

				return &node.FuncExpr{
					Type:      f,
					Body:      body,
					LambdaPos: lambdaPos,
					BodyExpr:  closure,
					Override:  methodOverride,
				}
			}
		}
	case token.LBrace:
		// have methods
		wm := &node.FuncWithMethodsExpr{
			FuncToken: tok.TokenLit,
			NameExpr:  f.NameExpr,
			LBrace:    p.Expect(token.LBrace),
		}

		p.ExprLevel++
		p.SkipSpace()

		for p.Token.Token != token.RBrace {
			p.SkipSpace()

			f := &node.FuncMethod{Doc: p.leadComment, Override: methodOverride}

			if p.Token.Token == token.Tilde {
				f.Override = true
				p.Expect(token.Tilde)
			}

			// `[T](x T) => …`: the method's type parameters (issue #23)
			if p.Token.Token == token.LBrack {
				f.TypeParams = p.parseTypeParams()
			}

			if paren := p.ParseParemExpr(token.LParen, token.RParen); paren != nil && p.Errors.Len() == 0 {
				var err *node.NodeError

				if f.Params, err = paren.ToMultiParenExpr().ToFuncParams(); err != nil {
					p.Error(err.Pos(), err.Error())
					return
				} else {
					f.Return = p.ParseFuncReturnTypes()

					if p.Failed() {
						return
					}

					p.ExprLevel++
					f.Body, f.LambdaPos, f.BodyExpr = p.ParseBody()
					p.ExprLevel--

					if p.Failed() {
						return
					}

					wm.Methods = append(wm.Methods, f)
					p.ExpectSemi()
				}
			} else {
				return
			}
		}

		p.ExprLevel--
		wm.RBrace = p.Expect(token.RBrace)
		e = wm
	default:
		p.ErrorExpectToken(p.Token, token.LParen, token.LBrace)
	}

	return
}

func (p *Parser) ParsePropStmt() (stmt node.Stmt) {
	if p.Trace {
		defer untracep(tracep(p, "PropStmt"))
	}

	doc := p.leadComment
	e := p.ParsePropExprT(p.ExpectToken(token.Prop))

	if t, _ := e.(*node.PropExpr); t != nil {
		t.Doc = doc
		return &node.PropStmt{PropExpr: *t}
	}
	return &node.ExprStmt{Expr: e}
}

func (p *Parser) ParsePropExpr() (e node.Expr) {
	if p.Trace {
		defer untracep(tracep(p, "PropExpr"))
	}

	if p.Token.Token.Is(token.Prop) {
		return p.ParsePropExprT(p.ExpectToken(token.Prop))
	}

	p.ErrorExpectToken(p.Token, token.Prop)
	return &node.BadExpr{From: p.Token.Pos, To: p.Token.Pos}
}

// ParsePropExprT parses a property expression introduced by the `prop`
// keyword. It mirrors the func-with-methods body syntax: an optional name
// followed by either a single accessor `(params) <ret> {body}` or a brace
// block holding several accessors. A method with no parameters is the getter
// and a method with one parameter is a setter.
func (p *Parser) ParsePropExprT(tok PToken) (e node.Expr) {
	if p.Trace {
		defer untracep(tracep(p, "PropExprT"))
	}

	prop := &node.PropExpr{PropToken: tok.TokenLit}

	defer func() {
		if e == nil {
			e = &node.BadExpr{From: tok.Pos, To: p.Token.Pos}
		}
	}()

	if p.Token.Token == token.Ident {
		prop.NameExpr = p.ParseIdent()
		switch p.Token.Token {
		case token.Period, token.LBrack:
			prop.NameExpr = p.ParseSimpleSelectorExpr(prop.NameExpr)
		}
	}

	return p.parsePropBody(prop)
}

// parsePropBody parses a prop's accessor body into prop (whose name, if any, has
// already been parsed) and returns the completed PropExpr. It accepts:
//   - `=> expr`  — a read-only getter (prop as a closure);
//   - `<ret> => expr` — a typed read-only getter (no accessor parens needed);
//   - `(params) <ret> body` — a single accessor;
//   - `{ (params) body … }` — several accessors.
func (p *Parser) parsePropBody(prop *node.PropExpr) (e node.Expr) {
	// A read-only getter may declare its return type before `=>` without accessor
	// parens: `prop [name] <ret> => expr` (mirrors `prop [name]() <ret> => expr`).
	var ret []*node.TypedIdentExpr
	if p.Token.Token == token.Less {
		if ret = p.ParseFuncReturnTypes(); p.Failed() {
			return
		}
		if p.Token.Token != token.Lambda {
			p.ErrorExpectToken(p.Token, token.Lambda)
			return
		}
	}
	switch p.Token.Token {
	case token.Lambda:
		// getter-only prop: `prop [name] [<ret>] => expr` (like a closure).
		lp := p.Token.Pos
		p.Next()
		var body node.Expr
		if p.Token.Token.IsBlockStart() {
			body = &node.BlockExpr{BlockStmt: p.ParseBlockStmt()}
		} else {
			body = p.ParseExpr()
		}
		if p.Failed() {
			return
		}
		prop.Methods = append(prop.Methods, &node.FuncMethod{LambdaPos: lp, BodyExpr: body, Return: ret})
		prop.RBrace = body.End()
		e = prop
	case token.LParen:
		// single accessor: prop name(params) <ret> {body}
		m := p.parsePropMethod()
		if m == nil || p.Failed() {
			return
		}
		// A read-only getter never needs empty accessor parens: `prop [name]() => e`
		// is the redundant form of `prop [name] => e`. Reject it (setters and
		// block-body accessors, which need parens, are untouched).
		if m.BodyExpr != nil && m.ParamsEmpty() {
			p.Error(m.Pos(), "empty accessor parens on a read-only getter: write `prop [name] [<type>] => expr` without `()`")
			return
		}
		prop.Methods = append(prop.Methods, m)
		prop.RBrace = m.End()
		e = prop
	case token.LBrace:
		// several accessors: prop name { (params) {body} ... }
		prop.LBrace = p.Expect(token.LBrace)

		p.ExprLevel++
		p.SkipSpace()

		for p.Token.Token != token.RBrace {
			p.SkipSpace()

			m := p.parsePropMethod()
			if m == nil || p.Failed() {
				p.ExprLevel--
				return
			}
			prop.Methods = append(prop.Methods, m)
			p.ExpectSemi()
		}

		p.ExprLevel--
		prop.RBrace = p.Expect(token.RBrace)
		e = prop
	default:
		p.ErrorExpectToken(p.Token, token.Lambda, token.LParen, token.LBrace)
	}

	return
}

// parsePropMethod parses a single property accessor of the form
// `(params) <ret> {body}` (or `=> expr`). It returns nil on error.
func (p *Parser) parsePropMethod() (m *node.FuncMethod) {
	doc := p.leadComment
	var typeParams []*node.TypedIdentExpr
	if p.Token.Token == token.LBrack {
		typeParams = p.parseTypeParams()
	}
	paren := p.ParseParemExpr(token.LParen, token.RParen)
	if paren == nil || p.Errors.Len() != 0 {
		return nil
	}

	m = &node.FuncMethod{Doc: doc, TypeParams: typeParams}

	var err *node.NodeError
	if m.Params, err = paren.ToMultiParenExpr().ToFuncParams(); err != nil {
		p.Error(err.Pos(), err.Error())
		return nil
	}

	m.Return = p.ParseFuncReturnTypes()
	if p.Failed() {
		return nil
	}

	p.ExprLevel++
	m.Body, m.LambdaPos, m.BodyExpr = p.ParseBody()
	p.ExprLevel--

	if p.Failed() {
		return nil
	}
	return m
}

func (p *Parser) ParseMethodInterfaceStmt() node.Stmt {
	if p.Trace {
		defer untracep(tracep(p, "MethodInterfaceStmt"))
	}
	doc := p.leadComment
	e := p.ParseMethodInterfaceExprT(p.ExpectToken(token.Meti))
	if t, _ := e.(*node.MethodInterfaceExpr); t != nil {
		t.Doc = doc
		return &node.MethodInterfaceStmt{MethodInterfaceExpr: *t}
	}
	return &node.ExprStmt{Expr: e}
}

func (p *Parser) ParseMethodInterfaceExpr() node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "MethodInterfaceExpr"))
	}
	if p.Token.Token.Is(token.Meti) {
		return p.ParseMethodInterfaceExprT(p.ExpectToken(token.Meti))
	}
	p.ErrorExpectToken(p.Token, token.Meti)
	return &node.BadExpr{From: p.Token.Pos, To: p.Token.Pos}
}

// ParseMethodInterfaceExprT parses `meti Name? { (params) <return>, … }`. Each
// header is a func header written without the surrounding angle brackets.
func (p *Parser) ParseMethodInterfaceExprT(tok PToken) (e node.Expr) {
	if p.Trace {
		defer untracep(tracep(p, "MethodInterfaceExprT"))
	}

	mi := &node.MethodInterfaceExpr{MetiToken: tok.TokenLit}

	defer func() {
		if e == nil {
			e = &node.BadExpr{From: tok.Pos, To: p.Token.Pos}
		}
	}()

	if p.Token.Token == token.Ident {
		mi.NameExpr = p.ParseIdent()
	}

	mi.LBrace = p.Expect(token.LBrace)

	skipSeps := func() {
		for {
			p.SkipSpace()
			if p.Token.Token == token.Comma || p.Token.Token == token.Semicolon {
				p.Next()
				continue
			}
			return
		}
	}

	p.ExprLevel++
	skipSeps()
	for p.Token.Token != token.RBrace && p.Token.Token != token.EOF {
		if p.Token.Token != token.LParen && p.Token.Token != token.LBrack {
			p.ExprLevel--
			p.ErrorExpectToken(p.Token, token.LParen)
			return
		}
		h := p.parseInterfaceHeader()
		if h == nil || p.Failed() {
			p.ExprLevel--
			return
		}
		mi.Headers = append(mi.Headers, h)
		skipSeps()
	}
	p.ExprLevel--

	mi.RBrace = p.Expect(token.RBrace)

	if len(mi.Headers) == 0 {
		p.Error(tok.Pos, "meti: requires at least one method header")
	}
	e = mi
	return
}

// parseMetShortcut parses the MethodInterface shortcut `met<header, …>`: one or
// more bracket-less headers `(params) <return>` between the angle brackets, e.g.
// `met<(v)>` == `meti { (_ v) }` and `met<(int), (float) <str>>` two headers. It
// yields a MethodInterfaceExpr flagged Shortcut (the `met<…>` form is preserved
// by the formatter).
func (p *Parser) parseMetShortcut() node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "MetShortcut"))
	}
	doc := p.leadComment
	tok := p.ExpectToken(token.Method)
	mi := &node.MethodInterfaceExpr{MetiToken: tok.TokenLit, Shortcut: true, Doc: doc}

	p.Expect(token.Less)
	// Inside the angle brackets, headers are separated by commas or newlines
	// (either is optional); ExprLevel makes newlines skippable.
	p.ExprLevel++
	for {
		for p.Token.Token == token.Comma || p.Token.Token == token.Semicolon {
			p.Next()
		}
		p.SkipSpace()
		if p.Token.Token == token.Greater || p.Token.Token == token.EOF {
			break
		}
		h := p.parseInterfaceHeader()
		if h == nil || p.Failed() {
			break
		}
		mi.Headers = append(mi.Headers, h)
	}
	p.ExprLevel--
	p.expectGreater()

	if len(mi.Headers) == 0 {
		return &node.BadExpr{From: tok.Pos, To: p.Token.Pos}
	}
	return mi
}

// parseInterfaceHeader parses a bracket-less func header
// `[typeparams] (params) <return>`.
func (p *Parser) parseInterfaceHeader() *node.FuncHeaderExpr {
	doc := p.leadComment
	var typeParams []*node.TypedIdentExpr
	if p.Token.Token == token.LBrack {
		typeParams = p.parseTypeParams()
	}
	paren := p.ParseParemExpr(token.LParen, token.RParen)
	if paren == nil || p.Errors.Len() != 0 {
		return nil
	}
	params, err := paren.ToMultiParenExpr().ToFuncHeaderParams()
	if err != nil {
		p.Error(err.Pos(), err.Error())
		return nil
	}
	return &node.FuncHeaderExpr{
		Doc:        doc,
		FuncHeader: node.FuncHeader{TypeParams: typeParams, Params: params, Return: p.ParseFuncReturnTypes()},
	}
}

// ParseFuncHeaderExpr parses a func-header value `< (params) <return> >`.
func (p *Parser) ParseFuncHeaderExpr() node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "FuncHeaderExpr"))
	}

	return p.parseFuncHeaderBody(p.Expect(token.Less))
}

// parseFuncHeaderBody parses a function header whose opening `<` has already
// been consumed — openPos is where it was. The array-type parser needs this:
// `[]<(x int) <ret any>>` is the short form of `[]<<(x int) <ret any>>>`, so the
// `<` it took for the envelope turns out to be the header's.
func (p *Parser) parseFuncHeaderBody(openPos source.Pos) node.Expr {
	h := &node.FuncHeaderExpr{OpenPos: openPos}

	if p.Token.Token == token.LBrack {
		h.TypeParams = p.parseTypeParams()
	}

	if p.Token.Token == token.LParen {
		paren := p.ParseParemExpr(token.LParen, token.RParen)
		if paren == nil || p.Errors.Len() != 0 {
			return &node.BadExpr{From: h.OpenPos, To: p.Token.Pos}
		}
		params, err := paren.ToMultiParenExpr().ToFuncHeaderParams()
		if err != nil {
			p.Error(err.Pos(), err.Error())
			return &node.BadExpr{From: h.OpenPos, To: p.Token.Pos}
		}
		h.Params = params
	}

	h.Return = p.ParseFuncReturnTypes()
	h.ClosePos = p.expectGreater()
	return h
}

func (p *Parser) ParseBody() (b *node.BlockStmt, lambdaPos source.Pos, closure node.Expr) {
	if p.Trace {
		defer untracep(tracep(p, "Body"))
	}

	p.SkipSpace()

	if p.Token.Token == token.Lambda {
		lambdaPos = p.Token.Pos
		p.Next()
		if p.Token.Token.IsBlockStart() {
			closure = &node.BlockExpr{BlockStmt: p.ParseBlockStmt()}
		} else {
			closure = p.ParseExpr()
		}
	} else {
		b = p.ParseBlockStmt()
	}
	return
}

func (p *Parser) ParseStmtList(end ...token.Token) (list []node.Stmt) {
	if p.Trace {
		defer untracep(tracep(p, "StatementList"))
	}

	var s node.Stmt

loop:
	for {
		switch p.Token.Token {
		case token.EOF, token.RBrace:
			return
		case token.Semicolon:
			p.Next()
		default:
			for _, t := range end {
				if t == p.Token.Token {
					return
				}
			}
			if s = p.ParseStmt(); s != nil {
				switch s.(type) {
				case *node.EmptyStmt:
					continue loop
				case *node.CodeBeginStmt:
					if len(list) > 0 {
						prev := list[len(list)-1]
						if _, ok := prev.(*node.CodeEndStmt); ok {
							list = list[:len(list)-1]
							continue loop
						}
					}
				}
				list = append(list, s)
			}
		}
	}
}

// keywordAsName takes the current token, when it is a keyword, as the name it
// is written as: a member of a body — of an interface, a class, the meta of a
// contract — is a name, never a statement, so `if? any` is the field `if`.
// The keywords of the body itself (except) stay keywords.
func (p *Parser) keywordAsName(except ...token.Token) {
	if !p.Token.Token.IsKeyword() {
		return
	}
	for _, e := range except {
		if p.Token.Token == e {
			return
		}
	}
	p.Token.Literal = p.Token.Token.String()
	p.Token.Token = token.Ident
}

func (p *Parser) ParseIdent() *node.IdentExpr {
	pos := p.Token.Pos
	name := "_"

	if p.Token.Token == token.Ident {
		name = p.Token.Literal
		p.Next()
	} else {
		p.Expect(token.Ident)
	}
	return &node.IdentExpr{
		NamePos: pos,
		Name:    name,
	}
}

func (p *Parser) ParseTypedIdent() *node.TypedIdentExpr {
	ident := p.ParseIdent()
	// A `?` right after the name marks the identifier nullable — it accepts nil in
	// addition to its declared types (`x? int`, `x? int|str`).
	var nullable bool
	if p.Token.Is(token.Question) {
		nullable = true
		p.Next()
		p.SkipSpace()
	}
	return &node.TypedIdentExpr{
		Ident:    ident,
		Type:     p.ParseTypes(),
		Nullable: nullable,
	}
}

// parseTypeParams parses a type-parameter list `[T indexable, K int|uint, …]`.
// The opening '[' must be the current token. Each entry is a typed identifier
// (a name followed by its constraint type), mirroring a parameter type.
func (p *Parser) parseTypeParams() (out []*node.TypedIdentExpr) {
	if p.Trace {
		defer untracep(tracep(p, "TypeParams"))
	}
	p.Expect(token.LBrack)
	p.SkipSpace()
	for p.Token.Token != token.RBrack && p.Token.Token != token.EOF {
		out = append(out, p.ParseTypedIdent())
		p.SkipSpace()
		if p.Token.Token != token.Comma {
			break
		}
		p.Next() // consume ','
		p.SkipSpace()
	}
	p.Expect(token.RBrack)
	return
}

// peekTypeParamsAfterLBrack reports whether the current '[' begins a
// type-parameter list `[IDENT TYPE …]` rather than an index expression. A type
// parameter is a name followed by a constraint type, so the distinguishing shape
// is '[' IDENT (IDENT | a structural-type start). No tokens are consumed.
func (p *Parser) peekTypeParamsAfterLBrack() bool {
	var toks []PToken
	p.PeekCb(func(t PToken) bool {
		if t.IsSpace() {
			return true
		}
		toks = append(toks, t)
		return len(toks) < 3
	})
	if len(toks) < 2 || toks[0].Token != token.Ident {
		return false
	}
	switch toks[1].Token {
	case token.Ident, token.Meti, token.Interface, token.Method:
		return true
	case token.Comma:
		// `[K, V]` — names, a list (issue #23)
		return true
	case token.RBrack:
		// `[T](…)` — one name, then the params (issue #23)
		return len(toks) > 2 && toks[2].Token == token.LParen
	}
	return false
}

// structuralTypeHere reports whether the CURRENT token begins a structural type
// the expression parser would otherwise read as an operator — `[]…` (an index)
// or `<(…` (a comparison). Used where a name has just been read and its type may
// follow, as in the named section of a parameter list (`; xs []int = []`).
func (p *Parser) structuralTypeHere() bool {
	switch p.Token.Token {
	case token.LBrack:
		return p.PeekNoSpace().Token == token.RBrack
	case token.Less:
		return p.PeekNoSpace().Token == token.LParen
	}
	return false
}

// peekStructuralTypeAfterIdent reports whether what follows the CURRENT ident is
// that ident's type, for the two type forms the expression parser would
// otherwise swallow: an array type (`xs []int`, whose `[` reads as an index) and
// a function-header type (`cb <(x int)>`, whose `<` reads as a comparison). A
// type written with a name (`x int`) needs no lookahead — the expression parser
// stops at it by itself. No tokens are consumed.
//
// `[` `]` is unambiguous: an empty index is not an expression. A `<` is not, so
// it is taken as a header only when it opens a parameter list AND the matching
// `>` is followed by an item separator — `a < (b) > c` keeps being the
// comparison it looks like.
func (p *Parser) peekStructuralTypeAfterIdent() bool {
	var (
		toks []PToken
		// nlBefore[i] tells whether a newline separates toks[i] from what
		// precedes it — a newline separates items, so it ends the ident's type.
		nlBefore []bool
		nl       bool
	)
	p.PeekCb(func(t PToken) bool {
		if t.IsSpace() {
			if strings.ContainsAny(t.Literal, "\r\n") {
				nl = true
			}
			return true
		}
		toks = append(toks, t)
		nlBefore = append(nlBefore, nl)
		nl = false
		if len(toks) == 1 {
			// Only `[` and `<` are ambiguous, and neither may sit on the line
			// below the name it types.
			if nlBefore[0] || (t.Token != token.LBrack && t.Token != token.Less && t.Token != token.Mul) {
				return false
			}
		}
		return len(toks) < 64 // enough to close a header; bail out on anything longer
	})
	if len(toks) == 0 || nlBefore[0] {
		return false
	}

	switch toks[0].Token {
	// `p *[]int`, `p *<int|str>` — never an expression (`x * []` / `x * <`), so a
	// pointer type. The plain `p *int` IS a valid product; it is reinterpreted
	// only where a parameter is expected (see node.PtrParam).
	case token.Mul:
		if len(toks) < 2 {
			return false
		}
		switch toks[1].Token {
		case token.Less, token.Shl:
			return true
		case token.LBrack:
			return len(toks) > 2 && toks[2].Token == token.RBrack
		}
		return false
	case token.LBrack:
		if len(toks) > 1 && toks[1].Token == token.RBrack {
			return true
		}
		// `v [2]int`, `v [..3]str` — a level with its size: spaced from the
		// name (`v[2]` is an index), and a type after its `]`
		return p.Token.Pos+source.Pos(len(p.Token.Literal)) < toks[0].Pos && sizedLevelTypeAhead(toks, nlBefore)
	case token.Less:
		// `<(`: a header's parameter list. Walk to the matching `>` — angle
		// tokens inside the parameter parens belong to the parameters' own
		// types, so parens are counted first.
		if len(toks) < 2 || toks[1].Token != token.LParen {
			return false
		}
		var angle, paren int
		for i, t := range toks {
			switch t.Token {
			case token.LParen:
				paren++
			case token.RParen:
				paren--
			case token.Less:
				angle++
			case token.Shl:
				angle += 2
			case token.Greater:
				angle--
			case token.Shr:
				angle -= 2
			case token.TripleGreater:
				angle -= 3
			}
			if paren != 0 || angle > 0 || i == 0 {
				continue
			}
			// What follows the header decides: an item separator, a newline or
			// the end of the list means it WAS a type; anything else means the
			// `<` was a comparison.
			if i+1 == len(toks) || nlBefore[i+1] {
				return true
			}
			switch toks[i+1].Token {
			case token.Comma, token.Semicolon, token.RParen, token.RBrack,
				token.RBrace, token.Assign, token.EOF:
				return true
			}
			return false
		}
		return false
	}
	return false
}

// sizedLevelTypeAhead reports whether toks, from the `[` of toks[0], are the
// levels of an array type with a size — `[2]int`, `[..3][]str`, `[n]<int|str>`:
// the brackets close, and on the same line a type follows (a name, another
// level, an envelope, a pointer). `[1, 2]`, `[1]` before `)` or `,` are not.
func sizedLevelTypeAhead(toks []PToken, nlBefore []bool) bool {
	depth := 0
	for i, t := range toks {
		switch t.Token {
		case token.LBrack, token.LParen, token.LBrace:
			depth++
		case token.RBrack, token.RParen, token.RBrace:
			depth--
			if depth > 0 {
				continue
			}
			if depth < 0 || t.Token != token.RBrack || i+1 >= len(toks) || nlBefore[i+1] {
				return false
			}
			switch toks[i+1].Token {
			case token.Ident, token.Less, token.Shl, token.Mul:
				return true
			case token.LBrack:
				// another level: decided by it
				return sizedLevelTypeAhead(toks[i+1:], nlBefore[i+1:]) ||
					(i+2 < len(toks) && toks[i+2].Token == token.RBrack)
			}
			return false
		case token.Comma, token.Assign, token.Define, token.EOF:
			if depth == 1 {
				return false // a list or an assignment inside: not a size
			}
		}
	}
	return false
}

// ParseFuncReturnTypes parses an optional function return-type list following
// the parameter list, of the form "<T>" (single) or "<T1, T2, ...>" (multiple).
// Each entry is a typed ident, so bare types ("<int>") and named returns
// ("<x int>") are both supported; a `?` after the type ("<T?>") says nil is
// returned too. It returns nil when no return type is present.
func (p *Parser) ParseFuncReturnTypes() (types []*node.TypedIdentExpr) {
	if p.Token.Token != token.Less {
		return nil
	}

	if p.Trace {
		defer untracep(tracep(p, "FuncReturnTypes"))
	}

	p.Next() // consume '<'
	p.SkipSpace()

	for p.Token.Token != token.Greater && p.Token.Token != token.EOF {
		var ti *node.TypedIdentExpr
		if p.Token.Token != token.Ident && p.isTypeStart() {
			// a structural type, unnamed: `<[]int>`
			ti = &node.TypedIdentExpr{Ident: node.EIdent("", p.Token.Pos), Type: p.ParseTypes()}
		} else {
			ti = p.ParseTypedIdent()
		}

		// An unnamed generic or selector return type (`<iterable[K, V]>`,
		// `<mod.T>`): ParseTypedIdent read its name as the ident and stopped
		// at `[` / `.`.
		if len(ti.Type) == 0 && p.Token.Token.Is(token.LBrack, token.Period) {
			ti.Type = []*node.TypeExpr{{Expr: p.ParseSimpleSelectorExpr(ti.Ident)}}
			ti.Ident = node.EIdent("", ti.Ident.Pos())
		}
		p.SkipSpace()

		// a union whose first member was read as the type above
		if len(ti.Type) == 1 && ti.Ident.Name == "" && p.Token.Token == token.Or {
			for p.Token.Token == token.Or {
				p.Next() // consume '|'
				p.SkipSpace()
				ti.Type = append(ti.Type, p.parseType())
				p.SkipSpace()
			}
		}

		// An unnamed union return type (`<int|str>`): ParseTypedIdent read the
		// first member as the ident and stopped at `|` (a named return `<x int|str>`
		// is already handled by ParseTypes). Fold that member and the trailing
		// `| member` list into the type set, leaving the entry unnamed so the
		// return may be any of the union's types.
		if len(ti.Type) == 0 && p.Token.Token == token.Or {
			if ti.Nullable {
				p.Error(p.Token.Pos, "the `?` of a union goes after its last type: `T1|T2?`")
			}
			ti.Type = []*node.TypeExpr{node.EType(ti.Ident)}
			for p.Token.Token == token.Or {
				p.Next() // consume '|'
				p.SkipSpace()
				ti.Type = append(ti.Type, p.parseType())
				p.SkipSpace()
			}
			ti.Ident = node.EIdent("", ti.Ident.Pos())
		}
		// the `?`, nil returned too: after the name when there is one (`<tb?
		// Table>`, as a field's), after the whole type when there is none
		// (`<T?>`, `<int|str?>`, `<mod.T?>`)
		if p.Token.Token == token.Question {
			if ti.Ident.Name != "" && len(ti.Type) > 0 {
				p.Error(p.Token.Pos, "the `?` of a named return goes after its name: `"+ti.Ident.Name+"? …`")
			}
			ti.Nullable = true
			p.Next()
			p.SkipSpace()
		}
		types = append(types, ti)

		if p.Token.Token != token.Comma {
			break
		}
		p.Next() // consume ','
		p.SkipSpace()
	}

	// all named or none: a lone item is a type here, a name in a param list
	named := func(ti *node.TypedIdentExpr) bool { return ti.Ident.Name != "" && len(ti.Type) > 0 }
	for _, ti := range types {
		if named(ti) != named(types[0]) {
			p.Error(ti.Pos(), "a return list names all its values or none")
			break
		}
	}

	p.expectGreater()
	return
}

// peekNullableParam reports whether the current ident begins a nullable param
// `x? T` rather than a ternary `x ? a : b`: no `:` of its own follows before
// the item ends. No tokens are consumed.
func (p *Parser) peekNullableParam() bool {
	if p.Token.Token != token.Ident {
		return false
	}
	var (
		depth, n int
		result   bool
	)
	p.PeekCb(func(t PToken) bool {
		if n == 0 {
			if n++; t.Token != token.Question {
				return false
			}
			return true
		}
		if t.IsSpace() {
			return true
		}
		n++
		if n > 256 {
			return false
		}
		switch t.Token {
		case token.LParen, token.LBrack, token.LBrace:
			depth++
		case token.RParen, token.RBrack, token.RBrace:
			if depth == 0 {
				result = n > 2
				return false
			}
			depth--
		case token.Comma, token.Semicolon:
			if depth == 0 {
				result = n > 2
				return false
			}
		case token.Colon, token.EOF:
			if depth == 0 || t.Token == token.EOF {
				return false
			}
		}
		return true
	})
	return result
}

// peekFuncReturnTypeThen reports whether the current '<' token begins a function
// return-type list — a balanced "<...>" immediately followed by one of the given
// body-start tokens — rather than a comparison operator. It is used to
// disambiguate, e.g., the shorthand "name(params) <ret> {body}" from the
// comparison "name(params) < x". No tokens are consumed.
func (p *Parser) peekFuncReturnTypeThen(follow ...token.Token) bool {
	if p.Token.Token != token.Less {
		return false
	}

	var (
		depth  = 1 // the current token is the opening '<'
		closed bool
		result bool
	)

	p.PeekCb(func(t PToken) bool {
		if t.IsSpace() {
			return true
		}

		if closed {
			// the token right after the balanced "<...>" decides it.
			result = t.Token.Is(follow...)
			return false
		}

		switch t.Token {
		case token.Less:
			depth++
		case token.Greater:
			if depth--; depth == 0 {
				closed = true
			}
		case token.Ident, token.Or, token.Comma, token.Period,
			token.LParen, token.RParen, token.LBrack, token.RBrack, token.Int, token.Question:
			// tokens that may appear within a (typed) return list.
		default:
			// anything else means this is not a return-type list.
			return false
		}
		return true
	})

	return result
}

// peekFuncReturnTypeThenBody reports whether the current '<' begins a return-type
// list followed by a block or lambda body ('{' or '=>').
func (p *Parser) peekFuncReturnTypeThenBody() bool {
	return p.peekFuncReturnTypeThen(token.LBrace, token.Lambda)
}

func (p *Parser) ParseSimpleSelectorExpr(x node.Expr) node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "SimpleSelectorExpr"))
	}

L:
	for {
		switch p.Token.Token {
		case token.Period:
			p.Next()

			switch p.Token.Token {
			case token.Ident, token.LParen:
				x = p.ParseSimpleSelector(x)
			default:
				pos := p.Token.Pos
				p.ErrorExpected(pos, "simple selector")
				p.advance(stmtStart)
				return &node.BadExpr{From: pos, To: p.Token.Pos}
			}
		case token.LBrack:
			x = p.parseIndexOrTypeArgs(x)
		default:
			break L
		}
	}
	return x
}

// isTypeStart reports whether the current token can begin a type in a type list:
// an identifier (a named/selector type), a `meti { … }` / `interface { … }`
// literal, or the `met <header>` shortcut — the latter three are structural
// types (e.g. `cb meti{(int)<float>}`).
func (p *Parser) isTypeStart() bool {
	switch p.Token.Token {
	case token.Ident, token.Meti:
		return true
	case token.Method:
		return p.Peek().Token == token.Less
	case token.Enum:
		// `enum { … }` written where a type goes — an enum declared inline, as
		// the type of the field it belongs to. Inline it is anonymous: the name
		// would have nothing to name but the field it is already on.
		return p.Peek().Token == token.LBrace
	case token.Less, token.Shl:
		// `<(x int) <ret any>>` — a function header as a type. A `<<` is a
		// array envelope plus the header's own `<`.
		return true
	case token.LBrack:
		// `[]T` — an array type; `[2]T`, `[..3]T` — one with a size: a type
		// after its `]`, on the same line.
		if p.Peek().Token == token.RBrack {
			return true
		}
		toks := []PToken{p.Token}
		nlBefore := []bool{false}
		nl := false
		p.PeekCb(func(t PToken) bool {
			if t.IsSpace() {
				nl = nl || strings.ContainsAny(t.Literal, "\r\n")
				return true
			}
			toks = append(toks, t)
			nlBefore = append(nlBefore, nl)
			nl = false
			return len(toks) < 64
		})
		return sizedLevelTypeAhead(toks, nlBefore)
	case token.Mul:
		// `*T` — a pointer type (`*int`, `*[]str`, `*<int|str>`).
		switch p.Peek().Token {
		case token.Ident, token.LBrack, token.Less, token.Shl, token.Mul:
			return true
		}
	}
	return false
}

// parseTypeUnionExpr parses a first-class type-union value `type <T1|T2|…>`. The
// current token is the contextual `type` identifier.
func (p *Parser) parseTypeUnionExpr() node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "TypeUnionExpr"))
	}
	typePos := p.Token.Pos
	p.Next()             // consume `type`
	p.Expect(token.Less) // consume `<`
	types := p.ParseTypes()
	if len(types) == 0 {
		p.Error(p.Token.Pos, "expected a type after `type <`")
	}
	p.Expect(token.Greater) // consume `>`
	return &node.TypeUnionExpr{TypePos: typePos, Types: types}
}

// isTypeUnionDeclStart reports whether the current `type` identifier begins a
// `type NAME <…>` declaration (contextual: `type` followed by a name and `<`).
func (p *Parser) isTypeUnionDeclStart() bool {
	name := p.Peek()
	if name.Token != token.Ident {
		return false
	}
	return p.PeekC(2)[1].Token == token.Less
}

// isInterfaceDeclStart reports whether the current `interface` identifier begins
// an interface literal — `interface { … }`, `interface NAME { … }`, or an array
// interface `interface [NAME] []… …` — as opposed to a plain `interface`
// identifier.
func (p *Parser) isInterfaceDeclStart() bool {
	switch next := p.Peek(); next.Token {
	case token.LBrace, token.LBrack: // interface { … } / interface []…
		return true
	case token.Ident:
		switch p.PeekC(2)[1].Token {
		case token.LBrace, token.LBrack: // interface NAME { … } / interface NAME []…
			return true
		}
	}
	return false
}

// isDeclBodyStart reports whether the current contextual keyword (`class`,
// `mixin` or `type`) begins a `{ … }`-body declaration — the keyword followed by
// `{`, or by a NAME and `{` — as opposed to being an ordinary identifier (a
// parameter name, a variable, a value).
func (p *Parser) isDeclBodyStart() bool {
	switch next := p.Peek(); next.Token {
	case token.LBrace:
		return true
	case token.Ident:
		return p.PeekC(2)[1].Token == token.LBrace || p.typeParamsThenBrace(2)
	}
	return false
}

// typeParamsThenBrace reports whether the token at offset n (1 is the next) is
// the `[` of a generic's type parameters — `class Box[T] {`, `interface
// Pair[K, V] {` —: a `[` with a name after it, its matching `]`, then `{`.
func (p *Parser) typeParamsThenBrace(n int) bool {
	var (
		i, depth int
		ok       bool
	)
	p.PeekCb(func(t PToken) bool {
		if t.IsSpace() {
			return true
		}
		i++
		switch {
		case i < n:
			return true
		case i == n:
			return t.Token == token.LBrack
		case i == n+1:
			depth = 1
			return t.Token == token.Ident
		case depth == 0:
			ok = t.Token == token.LBrace
			return false
		}
		switch t.Token {
		case token.LBrack:
			depth++
		case token.RBrack:
			depth--
		case token.EOF, token.LBrace, token.RBrace:
			return false
		}
		return true
	})
	return ok
}

// isTypedDictStart reports whether the current `type` begins a typed dict
// type (issue #19): `type NAME dict[…]` / `type NAME dict` — named: a
// declaration in statement position, a named value elsewhere —, or, unnamed,
// `type dict[…]` / `type dict`.
func (p *Parser) isTypedDictStart(named bool) bool {
	toks := p.PeekC(3)
	kind := func(t PToken) bool { return t.Literal == "dict" || t.Literal == "keyValueArray" }
	if named {
		return toks[0].Token == token.Ident && !kind(toks[0]) &&
			toks[1].Token == token.Ident && kind(toks[1])
	}
	return toks[0].Token == token.Ident && kind(toks[0])
}

// parseTypedDictType parses `type [NAME] dict[ [K, ] V ]`.
func (p *Parser) parseTypedDictType() *node.TypedDictTypeExpr {
	e := &node.TypedDictTypeExpr{TypePos: p.Token.Pos}
	p.Next() // `type`
	if p.Token.Literal != "dict" && p.Token.Literal != "keyValueArray" {
		e.Name = p.ParseIdent()
	}
	e.Kind = p.Token.Literal
	e.EndPos = p.Token.Pos + source.Pos(len(e.Kind))
	p.Next() // `dict` / `keyValueArray`
	if p.Token.Token == token.LBrack {
		p.Next()
		for p.Token.Token != token.RBrack && p.Token.Token != token.EOF {
			e.Args = append(e.Args, p.ParseExpr())
			if p.Token.Token != token.Comma {
				break
			}
			p.Next()
		}
		e.EndPos = p.Expect(token.RBrack) + 1
	}
	return e
}

// isTypedArrayDeclStart reports whether the current `type` identifier begins a
// `type NAME []…` typed-array type declaration (`type` + a name + `[]`).
func (p *Parser) isTypedArrayDeclStart() bool {
	if p.Peek().Token != token.Ident {
		return false
	}
	// `type NAME []…`, `type NAME [2]…`, `type NAME [..3]…`
	return p.PeekC(2)[1].Token == token.LBrack
}

// parseTypedArrayTypeStmt parses a typed-array type declaration:
//
//	type numerics []<int|uint|float>     // element types in an envelope
//	type ints []int                      // one bare element type
//	type users []{ name; id }            // an inline interface element
//	type users [] interface { name; id } // the same, long form
//	type grid [][]int                    // deeper nesting
//	type nums []int { new(…) {…}; props {…}; methods {…} } // with members
func (p *Parser) parseTypedArrayTypeStmt() node.Stmt {
	if p.Trace {
		defer untracep(tracep(p, "TypedArrayTypeStmt"))
	}
	s := &node.TypedArrayTypeStmt{TypePos: p.Token.Pos, Doc: p.leadComment, Meta: p.takeMeta()}
	p.Next() // consume `type`
	s.NameExpr = p.ParseIdent()
	s.Depth, s.Dims = p.parseArrayDims()

	switch {
	case p.Token.Token == token.Ident && p.Token.Literal == "interface" && p.Peek().Token == token.LBrace:
		p.Next() // the long form `[] interface { … }`
		fallthrough
	case p.Token.Token == token.LBrace:
		s.ElemIface = p.parseInterfaceBody(PToken{}, nil)
	case p.Token.Token == token.Less || p.Token.Token == token.Shl:
		p.consumeLess()
		p.SkipSpace()
		if s.ElemTypes = p.ParseTypes(); len(s.ElemTypes) == 0 {
			p.ErrorExpected(p.Token.Pos, "element type")
		}
		p.SkipSpace()
		s.RAngle = p.expectGreater()
	case p.isTypeStart():
		if t := p.parseType(); t != nil {
			s.ElemTypes = []*node.TypeExpr{t}
		}
	default:
		p.ErrorExpected(p.Token.Pos, "'{', 'interface { … }' or an element type after `[]`")
		return s
	}

	// An optional class-like member block on the same line:
	// `type T []int { field; new(…) {…}; props {…}; methods {…} }`.
	if !p.Failed() && p.Token.Token == token.LBrace {
		body := p.parseClassBody(PToken{}, nil)
		if body != nil {
			if len(body.Parents) > 0 || len(body.Use) > 0 || body.This != nil || len(body.Call) > 0 {
				p.Error(body.LBrace, "a typed array type body allows only fields, `new`, `props` and `methods`")
			}
			s.Body = body
		}
	}
	return s
}

// parseTypeUnionDeclStmt parses `type NAME <T1|T2|…>`, sugar for
// `const NAME = type <T1|T2|…>`.
func (p *Parser) parseTypeUnionDeclStmt() node.Stmt {
	if p.Trace {
		defer untracep(tracep(p, "TypeUnionDeclStmt"))
	}
	tokPos := p.Token.Pos
	meta := p.takeMeta()
	p.Next() // consume `type`
	name := p.ParseIdent()
	p.Expect(token.Less)
	types := p.ParseTypes()
	if len(types) == 0 {
		p.Error(p.Token.Pos, "expected a type after `type "+name.Name+" <`")
	}
	greater := p.Expect(token.Greater)
	value := &node.TypeUnionExpr{TypePos: tokPos, Types: types, Decl: true, Meta: meta}
	return &node.DeclStmt{Decl: &node.GenDecl{
		TokPos: tokPos,
		Tok:    token.Const,
		Specs: []node.Spec{&node.ValueSpec{
			Idents: []*node.IdentExpr{name},
			Values: []node.Expr{value},
		}},
		Rparen: greater,
	}}
}

func (p *Parser) parseType() (t *node.TypeExpr) {
	switch p.Token.Token {
	case token.Meti:
		return &node.TypeExpr{Expr: p.ParseMethodInterfaceExpr()}
	case token.Method:
		return &node.TypeExpr{Expr: p.parseMetShortcut()}
	// `enum { … }` — an enum declared where its type is used, instead of beside
	// it.
	case token.Enum:
		return &node.TypeExpr{Expr: p.ParseEnumExpr()}
	// `[]T`, `[][]T`, `[]<T1|T2>` — an array type.
	case token.LBrack:
		return &node.TypeExpr{Expr: p.parseArrayType()}
	// `*T`, `*<T1|T2>` — a pointer type.
	case token.Mul:
		return &node.TypeExpr{Expr: p.parsePtrType()}
	// `<(x int) <ret any>>` — a function header as a type.
	case token.Less:
		return &node.TypeExpr{Expr: p.ParseFuncHeaderExpr()}

	case token.Ident:
		switch {
		// `type<X>` in a parameter-type position is a meta type matching the type
		// VALUE X (not an instance). At an expression position `type <…>` is a
		// TypeUnion instead; here only the meta form is valid.
		case p.Token.Literal == "type" && p.Peek().Token == token.Less:
			return &node.TypeExpr{Expr: p.parseMetaTypeExpr()}
		// `interface { … }` / `interface P []` — an interface type literal
		// (`interface` is a contextual keyword; only `{`/`[` after it opens one).
		case p.Token.Literal == "interface" && (p.Peek().Token == token.LBrace || p.Peek().Token == token.LBrack):
			return &node.TypeExpr{Expr: p.ParseInterfaceExpr()}
		// `contract { … }` — an anonymous contract as a type (a param's)
		case p.Token.Literal == "contract" && p.Peek().Token == token.LBrace:
			return &node.TypeExpr{Expr: p.parseContractExpr(false)}
		// `class { … }` — an anonymous class declared where its type is used:
		// a field whose value is a record of its own (`a class { b int }`),
		// nested to any depth, as `interface { … }` is for an interface.
		case p.Token.Literal == "class" && p.Peek().Token == token.LBrace:
			return &node.TypeExpr{Expr: p.ParseClassExpr()}
		}
	}
	// a name, a selector of one (`models.Page`), a generic given its type
	// arguments (`Box[int]`, `Pair[str, int]`, ParseSimpleSelectorExpr)
	return &node.TypeExpr{Expr: p.ParseSimpleSelectorExpr(p.ParseIdent())}
}

// parseArrayType parses an array type written where a type goes: the `[]` repeated is
// the nesting depth, and the element is either ONE type (`[]int`) or several
// enveloped in angle brackets (`[]<int|str>`). Inside the envelope the element
// types are read by the same parser as anywhere else, so an array of function
// headers is `[]<<(x int) <ret any>>`.
func (p *Parser) parseArrayType() node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "ArrayType"))
	}

	e := &node.ArrayTypeExpr{LBrack: p.Token.Pos}
	e.Depth, e.Dims = p.parseArrayDims()
	p.SkipSpace()

	// `<` opens the envelope — and so does the first half of a `<<` the scanner
	// made of the envelope plus a function header's own `<`.
	if p.Token.Token == token.Less || p.Token.Token == token.Shl {
		openPos := p.Token.Pos
		e.Enveloped = true
		p.consumeLess()
		p.SkipSpace()

		// What follows the `<` begins a function header's parameter list, so
		// that `<` was the HEADER's own: this is the short form of a single
		// header element, `[]<(x int) <ret any>>`, with no envelope of its own.
		if p.Token.Token == token.LParen || p.Token.Token == token.LBrack {
			e.Enveloped = false
			e.Types = []*node.TypeExpr{{Expr: p.parseFuncHeaderBody(openPos)}}
			return e
		}

		e.Types = p.ParseTypes()
		p.SkipSpace()
		e.RAngle = p.expectGreater()
		return e
	}

	if t := p.parseType(); t != nil {
		e.Types = append(e.Types, t)
	}
	return e
}

// parseArrayDims consumes the levels of an array type, each `[]` or with its
// size — `[N]` exactly N, `[..B]` at most B, `[A..]` at least A, `[A..B]` —:
// how many, and their sizes (nil when no level has one).
func (p *Parser) parseArrayDims() (depth int, dims []*node.ArrayDim) {
	for p.Token.Token == token.LBrack {
		lbrack := p.Token.Pos
		p.Next()
		var d *node.ArrayDim
		if p.Token.Token != token.RBrack {
			d = p.parseArrayDim(lbrack)
		}
		rbrack := p.Expect(token.RBrack)
		if d != nil {
			d.RBrack = rbrack
		}
		dims = append(dims, d)
		depth++
	}
	if !node.HasArrayDims(dims) {
		dims = nil
	}
	return
}

// parseArrayDim parses the size between the brackets of a level: `N`, `..B`,
// `A..`, `A..B`; A stops at the `..` (noRangeOp), so `[n-1..n+1]` is a range.
func (p *Parser) parseArrayDim(lbrack source.Pos) *node.ArrayDim {
	d := &node.ArrayDim{LBrack: lbrack}
	if p.Token.Token == token.DotDot {
		d.Range = true
		p.Next()
		if p.Token.Token == token.RBrack {
			p.Error(p.Token.Pos, "expected the maximum size after `..` (`[..3]`), or a minimum before it (`[2..]`)")
			return d
		}
		d.Max = p.ParseExpr()
		return d
	}
	saved := p.noRangeOp
	p.noRangeOp = true
	x := p.ParseExpr()
	p.noRangeOp = saved
	if p.Token.Token == token.DotDot {
		d.Range, d.Min = true, x
		p.Next()
		if p.Token.Token != token.RBrack {
			d.Max = p.ParseExpr()
		}
		return d
	}
	d.Exact = x
	return d
}

// parsePtrType parses a pointer type written where a type goes: `*` then ONE
// type (`*int`, `*[]str`, `**int`) or several enveloped in angle brackets
// (`*<int|str>`), like an array type's element.
func (p *Parser) parsePtrType() node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "PtrType"))
	}
	e := &node.PtrTypeExpr{Star: p.Token.Pos}
	p.Next() // consume `*`
	p.SkipSpace()
	if p.Token.Token == token.Less || p.Token.Token == token.Shl {
		openPos := p.Token.Pos
		p.consumeLess()
		p.SkipSpace()
		// `*<(x int) <ret any>>`: the `<` is a function header's own.
		if p.Token.Token == token.LParen || p.Token.Token == token.LBrack {
			e.Types = []*node.TypeExpr{{Expr: p.parseFuncHeaderBody(openPos)}}
			return e
		}
		e.Enveloped = true
		e.Types = p.ParseTypes()
		p.SkipSpace()
		e.RAngle = p.expectGreater()
		return e
	}
	if t := p.parseType(); t != nil {
		e.Types = append(e.Types, t)
	}
	return e
}

// parseMetaTypeExpr parses `type<X>`; the current token is the contextual `type`
// identifier.
func (p *Parser) parseMetaTypeExpr() node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "MetaTypeExpr"))
	}
	typePos := p.Token.Pos
	p.Next()             // consume `type`
	p.Expect(token.Less) // consume `<`
	targets := p.parseMetaTargets()
	if len(targets) == 0 {
		p.Error(p.Token.Pos, "expected a type after `type<`")
	}
	gt := p.Expect(token.Greater) // consume `>`
	return &node.MetaTypeExpr{TypePos: typePos, Targets: targets, Gt: gt}
}

// parseMetaTargets parses the targets of `type<…>`: types, or a category
// written as its keyword — `type<enum>`, `type<class|enum>` (the compiler
// reads the categories: MetaKinds).
func (p *Parser) parseMetaTargets() (types []*node.TypeExpr) {
	for {
		switch {
		case p.Token.Token == token.Enum && p.Peek().Token != token.LBrace:
			// the category, not an inline `enum { … }`
			types = append(types, &node.TypeExpr{Expr: &node.IdentExpr{Name: "enum", NamePos: p.Token.Pos}})
			p.Next()
		case p.isTypeStart():
			types = append(types, p.parseType())
		default:
			return
		}
		if p.Token.Token != token.Or {
			return
		}
		p.Next()
	}
}

func (p *Parser) ParseTypes() (types []*node.TypeExpr) {
	if p.isTypeStart() {
		var (
			exists = map[string]any{}
			add    = func(t *node.TypeExpr) {
				s := t.String()
				if _, ok := exists[s]; !ok {
					types = append(types, t)
					exists[s] = nil
				}
			}
		)

		add(p.parseType())
		for p.Token.Token == token.Or {
			p.Next()
			add(p.parseType())
		}
	}
	return
}

func (p *Parser) ParseStmt() (stmt node.Stmt) {
	if p.Trace {
		defer untracep(tracep(p, "Statement"))
	}

	tok := p.Token
	defer func() {
		if p.Token.Token == tok.Token && p.Token.Pos == tok.Pos {
			p.Next()
		}
	}()

	stmt = p.ParseStmtHandler()

	if stmt == nil {
		pos := p.Token.Pos
		p.ErrorExpected(pos, "statement")
		p.advance(stmtStart)
		stmt = &node.BadStmt{From: pos, To: p.Token.Pos}
	}
	return
}

func (p *Parser) DefaultParseStmt() (stmt node.Stmt) {
do:
	// the inline checks (issue #22): `= EXPR`, `<<< text`
	switch p.Token.Token {
	case token.Assign:
		pos := p.Token.Pos
		p.Next()
		s := &node.ValueCheckStmt{EqPos: pos, Expr: p.ParseExpr()}
		p.ExpectSemi()
		return s
	case token.OutputCheck:
		s := &node.OutputCheckStmt{TokenPos: p.Token.Pos, Multi: p.Token.Flag(outputCheckMultiKey)}
		if s.Multi {
			s.Text = p.Token.Literal
		} else {
			s.Text = node.UnescapeOutputCheck(p.Token.Literal)
		}
		p.Next()
		s.EndPos = p.Token.Pos
		p.ExpectSemi()
		return s
	}
	// An optional `[k=v, …]` metadata block before a declaration (interface,
	// class, enum, func, …). Stashed in pendingMeta and attached by the
	// declaration parser; recognized as metadata only when a declaration follows.
	p.parseStmtMeta()
	// Contextual keywords: reserved-looking words that begin a statement only in a
	// specific shape and are ordinary identifiers everywhere else (a parameter
	// name, a variable, a value). Each guard checks the exact shape before
	// committing; order matters where a word has two forms (see `type`).
	if p.Token.Token == token.Ident {
		switch p.Token.Literal {
		case "test", "bench":
			// `test NAME { … }` / `bench NAME { … }` (NAME then `{`).
			if p.isTestStmtStart() {
				return p.ParseTestStmt()
			}
		case "example":
			// `example [NAME] { … }` (issue #22)
			if p.isExampleStmtStart() {
				return p.ParseExampleStmt()
			}
		case "delete":
			// `delete Target[.field] [keys]` — as a member (`obj.delete(…)`) it
			// stays an ordinary name.
			if p.isDeleteStmtStart() {
				return p.ParseDeleteStmt()
			}
		case "@import":
			// `@import "m"`, `@import "m" as name`, `@import { a, b: c } from "m"`
			// — the import of the templates (gadx), lowered to import("m").
			return p.ParseImportStmt()
		case "include":
			// `include ("a.gad", …)` — written like a call; a statement only when
			// immediately followed by `(`.
			if p.Peek().Token == token.LParen {
				return p.ParseIncludeStmt()
			}
		case "type":
			// `type NAME <T1|T2|…>` — a named type-union declaration (sugar for
			// `const NAME = type <…>`); otherwise `type [Name] { … }` — a static
			// type declaration.
			if p.isTypeUnionDeclStart() {
				return p.parseTypeUnionDeclStmt()
			}
			if p.isTypedArrayDeclStart() {
				return p.parseTypedArrayTypeStmt()
			}
			if p.isTypedDictStart(true) {
				// `type NAME dict[K, V]` (issue #19)
				s := &node.TypedDictTypeStmt{Doc: p.leadComment}
				s.Meta = p.takeMeta()
				meta := s.Meta
				s.TypedDictTypeExpr = *p.parseTypedDictType()
				s.Meta = meta
				return s
			}
			if p.isDeclBodyStart() {
				return p.ParseStaticTypeStmt()
			}
		case "class":
			// `class [Name] [extends …] { … }`.
			if p.isDeclBodyStart() {
				return p.ParseClassStmt()
			}
		case "mixin":
			// `mixin [Name] { … }`.
			if p.isDeclBodyStart() {
				return p.ParseMixinStmt()
			}
		case "interface":
			// `interface [Name] { … }` (or an array interface `interface [Name] [] …`).
			if p.isInterfaceDeclStart() {
				return p.ParseInterfaceStmt()
			}
		case "contract":
			// `contract NAME { … }`
			if p.isContractDeclStart() {
				return p.parseContractStmt()
			}
		}
	}
	switch p.Token.Token {
	case token.ConfigStart:
		return p.ParseConfigStmt()
	case token.MixedText:
		return p.ParseMixedTextStmt()
	case token.MixedCodeStart:
		n := &node.CodeBeginStmt{
			Lit: ast.Literal{
				Value: p.Token.Literal,
				Pos:   p.Token.Pos,
			},
			RemoveSpace:    RemoveSpaces(p.Token),
			RemoveAllSpace: RemoveAllSpaces(p.Token),
		}
		p.Next()
		return n
	case token.MixedCodeEnd:
		n := &node.CodeEndStmt{
			Lit: ast.Literal{
				Value: p.Token.Literal,
				Pos:   p.Token.Pos,
			},
			RemoveSpace:    RemoveSpaces(p.Token),
			RemoveAllSpace: RemoveAllSpaces(p.Token),
		}
		p.Next()
		return n
	case token.MixedValueStart:
		return p.ParseMixedValue()
	case token.Var, token.Const, token.Global, token.Param:
		return &node.DeclStmt{Decl: p.ParseDecl()}
	case token.LBrace:
		// `{ key, key2: target, **rest } := / = source` is a destructuring
		// statement, not a block (a block can never be an assignment LHS).
		if p.looksLikeCurlyDestructure() {
			return p.ParseCurlyDestructureStmt()
		}
		return p.ParseScopedBlockStmt()
	case token.Func:
		return p.ParseFuncStmt()
	case token.Prop:
		return p.ParsePropStmt()
	case token.Enum:
		return p.ParseEnumStmt()
	case token.Meti:
		return p.ParseMethodInterfaceStmt()
	case // simple statements
		token.Method, token.Ident, token.Int, token.Uint, token.Float, token.Decimal,
		token.Char, token.String, token.RawString, token.RawHeredoc, token.Heredoc, token.CodeStr, token.Symbol,
		token.True, token.False, token.Nil,
		token.LParen, token.LBrack, token.Add, token.Sub, token.Inc, token.Dec,
		token.Mul, token.And, token.Xor, token.Not, token.Import, token.Embed,
		token.Callee, token.Args, token.NamedArgs,
		token.StdIn, token.StdOut, token.StdErr,
		token.Yes, token.No,
		token.DotName, token.DotFile, token.IsMain, token.Module, token.Globals, token.Mod, token.Files, token.InterpolatedString, token.Raw,
		token.Match:
		s := p.ParseSimpleStmt(false)
		p.ExpectSemi()
		return s
	case token.Return:
		return p.ParseReturnStmt()
	case token.If:
		return p.ParseIfStmt()
	case token.For:
		return p.ParseForStmt()
	case token.Try:
		return p.ParseTryStmt()
	case token.Defer, token.DeferOk, token.DeferErr,
		token.Deferb, token.DeferbOk, token.DeferbErr:
		return p.ParseDeferStmt()
	case token.Throw:
		return p.ParseThrowStmt()
	case token.With:
		return p.ParseWithStmt()
	case token.Export:
		return p.ParseExportStmt()
	case token.Break, token.Continue:
		return p.ParseBranchStmt(p.Token.Token)
	case token.Semicolon:
		p.Next()
		goto do
	case token.RBrace:
		// semicolon may be omitted before a closing "}"
		return &node.EmptyStmt{Semicolon: p.Token.Pos, Implicit: true}
	}

	return
}

func (p *Parser) ParseConfigStmt() (c *node.ConfigStmt) {
	if p.Trace {
		defer untracep(tracep(p, "ConfigStmt"))
	}

	c = &node.ConfigStmt{
		ConfigPos: p.Token.Pos,
	}

	p.Next()

	kva := p.ParseKeyValueArrayLitAt(p.Token.Pos, token.ConfigEnd)

	for _, el := range kva.Elements {
		switch el := el.(type) {
		case *node.KeyValuePairLit:
			c.Elements = append(c.Elements, el)
		default:
			p.Error(el.Pos(), node.NewExpectedError(el, &node.KeyValuePairLit{}).Err)
		}
	}

	c.ParseElements()

	if c.Options.Mixed {
		p.Scanner.SetMode(p.Scanner.Mode() | ScanMixed)
	} else if c.Options.NoMixed {
		p.Scanner.SetMode(p.Scanner.Mode() &^ ScanMixed)
	}

	if c.Options.MixedStart != "" {
		p.Scanner.GetMixedDelimiter().Start = []rune(c.Options.MixedStart)
	}
	if c.Options.MixedEnd != "" {
		p.Scanner.GetMixedDelimiter().End = []rune(c.Options.MixedEnd)
	}

	p.Expect(token.ConfigEnd)
	return
}

func (p *Parser) ParseMixedValue() (ett *node.MixedValueStmt) {
	if p.Trace {
		defer untracep(tracep(p, "MixedValueStmt"))
	}
	ett = &node.MixedValueStmt{
		StartLit:        ast.Literal{Value: p.Token.Literal, Pos: p.Token.Pos},
		RemoveLeftSpace: RemoveSpaces(p.Token),
		RemoveLeftAll:   RemoveAllSpaces(p.Token),
		Eq:              p.Token.Data.Flag("eq"),
	}
	p.Next()
	ett.Expr = p.ParseExpr()
	p.SkipSpace()
	end := p.ExpectToken(token.MixedValueEnd)
	ett.RemoveRightSpace = RemoveSpaces(end)
	ett.RemoveRightAll = RemoveAllSpaces(end)
	ett.EndLit = ast.Literal{Value: end.Literal, Pos: end.Pos}
	return
}

func (p *Parser) ParseRawStrLit() (t *node.RawStrLit) {
	if p.Trace {
		defer untracep(tracep(p, "RawStrLit"))
	}
	t = &node.RawStrLit{
		Literal:    p.Token.Literal,
		LiteralPos: p.Token.Pos,
		Quoted:     p.Token.Literal[0] == '`',
	}
	p.Next()
	return
}

func (p *Parser) ParseMixedTextStmt() (t *node.MixedTextStmt) {
	if p.Trace {
		defer untracep(tracep(p, "MixedTextStmt"))
	}

	t = &node.MixedTextStmt{
		Lit: ast.Literal{
			Value: p.Token.Literal,
			Pos:   p.Token.Pos,
		},
	}

	switch p.PrevToken.Token {
	case token.MixedValueEnd, token.MixedCodeEnd:
		if RemoveAllSpaces(p.PrevToken) {
			t.Flags |= node.RemoveLeftAll
		} else if RemoveSpaces(p.PrevToken) {
			t.Flags |= node.RemoveLeftSpaces
		}
	}

	p.Next()

	switch p.Token.Token {
	case token.MixedCodeStart, token.MixedValueStart:
		if RemoveAllSpaces(p.Token) {
			t.Flags |= node.RemoveRightAll
		} else if RemoveSpaces(p.Token) {
			t.Flags |= node.RemoveRightSpaces
		}
	}

	return
}

func (p *Parser) ParseRawHeredocLit() (t *node.RawHeredocLit) {
	if p.Trace {
		defer untracep(tracep(p, "RawHeredocLit"))
	}
	t = &node.RawHeredocLit{
		Literal:    p.Token.Literal,
		LiteralPos: p.Token.Pos,
	}
	p.Next()
	return
}

func (p *Parser) ParseHeredocLit() (t *node.HeredocLit) {
	if p.Trace {
		defer untracep(tracep(p, "HeredocLit"))
	}
	t = &node.HeredocLit{
		Literal:    p.Token.Literal,
		LiteralPos: p.Token.Pos,
	}
	p.Next()
	return
}

func (p *Parser) ParseCodeStrLit() (t *node.CodeStrLit) {
	if p.Trace {
		defer untracep(tracep(p, "CodeStrLit"))
	}
	t = &node.CodeStrLit{
		Literal:    p.Token.Literal,
		LiteralPos: p.Token.Pos,
	}
	p.Next()
	return
}

func (p *Parser) ParseDecl() node.Decl {
	if p.Trace {
		defer untracep(tracep(p, "DeclStmt"))
	}
	switch p.Token.Token {
	case token.Param:
		return p.ParseParamDecl()
	case token.Global:
		return p.ParseGenDecl(p.Token.Token, p.ParseParamSpec)
	case token.Var, token.Const:
		return p.ParseGenDecl(p.Token.Token, p.ParseValueSpec)
	default:
		p.Error(p.Token.Pos, "only \"param, global, var\" declarations supported")
		return &node.BadDecl{From: p.Token.Pos, To: p.Token.Pos}
	}
}

func (p *Parser) ParseParamDecl() (d *node.GenDecl) {
	if p.Trace {
		defer untracep(tracep(p, "ParamDecl"))
	}

	d = &node.GenDecl{
		Tok:    p.Token.Token,
		TokPos: p.Token.Pos,
	}

	p.Next()

	switch p.Token.Token {
	case token.Pow:
		p.Next()
		d.Specs = append(d.Specs, &node.NamedParamSpec{
			Ident: p.ParseTypedIdent(),
			Var:   true,
		})
	case token.Mul:
		p.Next()
		d.Specs = append(d.Specs, &node.ParamSpec{
			Ident: p.ParseTypedIdent(),
			Var:   true,
		})
	case token.Ident:
		ident := p.ParseIdent()
		types := p.ParseTypes()

		if p.Token.Token == token.Assign {
			p.Next()
			d.Specs = append(d.Specs, &node.NamedParamSpec{
				Ident: &node.TypedIdentExpr{
					Ident: ident,
					Type:  types,
				},
				Value: p.ParseExpr(),
			})
		} else {
			d.Specs = append(d.Specs, &node.ParamSpec{
				Ident: &node.TypedIdentExpr{
					Ident: ident,
					Type:  types,
				},
			})
		}
	case token.LParen:
		paren := p.ParseParemExpr(token.LParen, token.RParen)
		fp, err := paren.ToMultiParenExpr().ToFuncParams()

		if err != nil {
			p.Error(err.Pos(), err.Error())
		}

		d.Lparen = fp.LParen
		d.Rparen = fp.RParen

		for _, value := range fp.Args.Values {
			d.Specs = append(d.Specs, &node.ParamSpec{
				Ident: value,
			})
		}

		if fp.Args.Var != nil {
			d.Specs = append(d.Specs, &node.ParamSpec{
				Ident: fp.Args.Var,
				Var:   true,
			})
		}

		for i, name := range fp.NamedArgs.Names {
			d.Specs = append(d.Specs, &node.NamedParamSpec{
				Ident: name,
				Value: fp.NamedArgs.Values[i],
			})
		}

		if fp.NamedArgs.Var != nil {
			d.Specs = append(d.Specs, &node.NamedParamSpec{
				Ident: &node.TypedIdentExpr{Ident: fp.NamedArgs.Var},
				Var:   true,
			})
		}
	}

	return
}

func (p *Parser) ParseGenDecl(
	keyword token.Token,
	fn func(token.Token, bool, []node.Spec, int) node.Spec,
) *node.GenDecl {
	if p.Trace {
		defer untracep(tracep(p, "GenDecl("+keyword.String()+")"))
	}
	doc := p.leadComment
	pos := p.Expect(keyword)
	var lparen, rparen source.Pos
	var list []node.Spec
	if p.Token.Token == token.LParen {
		lparen = p.Token.Pos
		p.Next()
		for i := 0; p.Token.Token != token.RParen && p.Token.Token != token.EOF; i++ { //nolint:predeclared
			at := p.Token.Pos
			list = append(list, fn(keyword, true, list, i))
			if p.Token.Pos == at {
				// a spec that reads nothing would be read again forever
				// (growing the list until the memory runs out)
				p.ErrorExpected(p.Token.Pos, keyword.String()+" spec")
				break
			}
		}
		rparen = p.Expect(token.RParen)
		p.ExpectSemi()
	} else {
		list = append(list, fn(keyword, false, list, 0))
		p.ExpectSemi()
	}

	return &node.GenDecl{
		TokPos: pos,
		Tok:    keyword,
		Lparen: lparen,
		Specs:  list,
		Rparen: rparen,
		Doc:    doc,
	}
}

func (p *Parser) ParseParamSpec(keyword token.Token, multi bool, prev []node.Spec, i int) (spec node.Spec) {
	if p.Trace {
		defer untracep(tracep(p, keyword.String()+"Spec"))
	}

	if multi {
		p.SkipSpace()
	}

	var (
		pos = p.Token.Pos

		ident    *node.TypedIdentExpr
		variadic bool
		named    bool
		value    node.Expr
	)

	if p.Token.IsSemi() {
		p.Next()
		if multi {
			p.SkipSpace()
		}
		named = true
	} else if i > 0 {
		switch t := prev[i-1].(type) {
		case *node.NamedParamSpec:
			if t.Value == nil {
				p.Error(pos, "unexpected arg declaration")
				p.ExpectSemi()
			}
			named = true
		case *node.ParamSpec:
			if t.Var {
				named = true
			}
		}
	}

	if p.Token.Token == token.Ident {
		ident = p.ParseTypedIdent()
	} else if keyword == token.Param && p.Token.Token == token.Mul {
		variadic = true
		p.Next()
		if p.Token.Token == token.Mul {
			named = true
			p.Next()
		}
		ident = p.ParseTypedIdent()
		if multi {
			p.SkipSpace()
		}
	}

	absentDefault := false
	if multi && p.Token.Token == token.Comma {
		p.Next()
		p.SkipSpace()
	} else if multi {
		// `= v` is a nil-or-absent default; for `global`, `!?= v` is an
		// absent-only default.
		if p.Token.Token == token.Assign ||
			(keyword == token.Global && p.Token.Token == token.AbsentAssign) {
			named = true
			absentDefault = p.Token.Token == token.AbsentAssign
			p.Next()
			value = p.ParseExpr()
			if p.Token.Token == token.Comma || (p.Token.Token == token.Semicolon && p.Token.Literal == "\n") {
				p.Next()
				p.SkipSpace()
			}
		} else if !named {
			p.ExpectSemi()
		}
	}

	if ident == nil {
		p.Error(pos, fmt.Sprintf("wrong %s declaration", keyword.String()))
		p.ExpectSemi()
	}

	if named {
		if value == nil && !variadic {
			p.Error(pos, fmt.Sprintf("wrong %s declaration", keyword.String()))
		}
		return &node.NamedParamSpec{
			Ident:         ident,
			Value:         value,
			AbsentDefault: absentDefault,
		}
	}

	return &node.ParamSpec{
		Ident: ident,
		Var:   variadic,
	}
}

func (p *Parser) ParseValueSpec(keyword token.Token, multi bool, prev []node.Spec, i int) node.Spec {
	if p.Trace {
		defer untracep(tracep(p, keyword.String()+"Spec"))
	}
	// lead doc comment precedes the spec; linked to the ident.
	doc := p.leadComment
	pos := p.Token.Pos

	// Destructuring declaration: `const/var { … } = v` or `[ … ] = v`.
	if p.Token.Token == token.LBrace || p.Token.Token == token.LBrack {
		var pattern node.Expr
		if p.Token.Token == token.LBrace {
			pattern = p.ParseCurlyPattern()
		} else {
			pattern = p.ParsePrimaryExpr() // an array literal `[a, b]`
		}
		p.SkipSpace()
		var value node.Expr
		if p.Token.Token == token.Assign {
			p.Next()
			value = p.ParseExpr()
		} else if keyword == token.Const {
			p.Error(p.Token.Pos, "missing initializer in const declaration")
		}
		if multi && p.Token.Token == token.Comma {
			p.Next()
		} else if multi {
			p.ExpectSemi()
		}
		return &node.ValueSpec{Pattern: pattern, Values: []node.Expr{value}, Data: i, Doc: doc}
	}

	var idents []*node.IdentExpr
	var values []node.Expr
	var types []*node.TypedIdentExpr
	if p.Token.Token == token.Ident {
		// a name and, as a param's (ParseTypedIdent), its types: `var x T = v`,
		// `const k? T|U = v`
		typed := p.ParseTypedIdent()
		ident := typed.Ident
		if len(typed.Type) > 0 || typed.Nullable {
			types = append(types, typed)
		}
		var expr node.Expr
		if p.Token.Token == token.Assign {
			p.Next()
			expr = p.ParseExpr()
		}
		if keyword == token.Const && expr == nil {
			if i == 0 {
				p.Error(p.Token.Pos, "missing initializer in const declaration")
			}
		}
		idents = append(idents, ident)
		values = append(values, expr)
		if multi && p.Token.Token == token.Comma {
			p.Next()
		} else if multi {
			p.ExpectSemi()
		}
		// INLINE / INLINE_VALUE: a doc trailing the spec on the same line
		// (`a /// doc` or `a = 1 /// doc`) is linked to this ident when there is
		// no lead doc.
		if doc == nil && p.lineComment != nil {
			// A doc trailing a comma-separated valueless identifier
			// (`f, g /// ...`) is ambiguous and not allowed.
			if expr == nil && len(prev) > 0 &&
				source.MustFileLine(p.File, prev[len(prev)-1].End()) ==
					source.MustFileLine(p.File, ident.Pos()) {
				p.Error(p.lineComment.Pos(),
					"doc comment is not allowed on a comma-separated identifier")
			}
			doc = p.lineComment
		}
	}
	if len(idents) == 0 {
		p.Error(pos, "wrong var declaration")
		p.ExpectSemi()
	}
	spec := &node.ValueSpec{
		Idents: idents,
		Values: values,
		Types:  types,
		Data:   i,
		Doc:    doc,
	}
	return spec
}

func (p *Parser) ParseElse(ifs bool) node.Stmt {
	if p.Trace {
		defer untracep(tracep(p, "Else"))
	}

	p.Expect(token.Else)
	p.SkipSpace()

	switch p.Token.Token {
	case token.If:
		if !ifs {
			p.Error(p.Token.Pos, "only else")
		}
		return p.ParseIfStmt()
	case token.MixedCodeEnd:
		b := p.ParseBlockStmt()
		p.ExpectSemi()
		return b
	case token.LBrace:
		return p.ParseBlockStmt()
	case token.Semicolon:
		p.ExpectSemi()
		return &node.BlockStmt{}
	default:
		b := &node.BlockStmt{}
		b.LBrace.Pos = p.Token.Pos
		if p.Token.Token != token.RBrace {
			b.Stmts = []node.Stmt{
				p.ParseSimpleStmt(false),
			}
		}
		b.RBrace = p.ExpectLit(token.RBrace)
		return b
	}
}

func (p *Parser) ParseForStmt() node.Stmt {
	if p.Trace {
		defer untracep(tracep(p, "ForStmt"))
	}

	pos := p.Expect(token.For)

	// for {}
	if p.Token.Token.IsBlockStart() {
		body := p.ParseBlockStmt()
		p.ExpectSemi()

		return &node.ForStmt{
			ForPos: pos,
			Body:   body,
		}
	}

	prevLevel := p.ExprLevel
	p.ExprLevel = -1

	var s1 node.Stmt
	if p.Token.Token != token.Semicolon { // skipping init
		s1 = p.parseHeaderStmt(true)
	}

	// for _ in seq {}            or
	// for value in seq {}        or
	// for key, value in seq {}
	if forInStmt, isForIn := s1.(*node.ForInStmt); isForIn {
		forInStmt.ForPos = pos
		p.ExprLevel = prevLevel
		forInStmt.Body = p.ParseBlockStmt(token.Else)
		if p.Token.Token == token.Else {
			forInStmt.Else = p.ParseElse(false).(*node.BlockStmt)
		} else if p.Token.Token != token.EOF {
			p.ExpectSemi()
		}
		return forInStmt
	}

	// for init; cond; post {}
	var s2, s3 node.Stmt
	if p.Token.Token == token.Semicolon {
		p.Next()
		if p.Token.Token != token.Semicolon {
			s2 = p.parseHeaderStmt(false) // cond
		}
		p.Expect(token.Semicolon)
		if !p.Token.Token.IsBlockStart() {
			s3 = p.parseHeaderStmt(false) // post
		}
	} else {
		// for cond {}
		s2 = s1
		s1 = nil
	}

	// body
	p.ExprLevel = prevLevel
	body := p.ParseBlockStmt()
	p.ExpectSemi()
	cond := p.MakeExpr(s2, "condition expression")
	return &node.ForStmt{
		ForPos: pos,
		Init:   s1,
		Cond:   cond,
		Post:   s3,
		Body:   body,
	}
}

func (p *Parser) ParseBranchStmt(tok token.Token) node.Stmt {
	if p.Trace {
		defer untracep(tracep(p, "BranchStmt"))
	}

	pos := p.Expect(tok)

	var label *node.IdentExpr
	if p.Token.Token == token.Ident {
		label = p.ParseIdent()
	}
	p.ExpectSemi()
	return &node.BranchStmt{
		Token:    tok,
		TokenPos: pos,
		Label:    label,
	}
}

func (p *Parser) ParseIfStmt() node.Stmt {
	if p.Trace {
		defer untracep(tracep(p, "IfStmt"))
	}

	pos := p.Expect(token.If)
	init, cond := p.ParseIfHeader()

	body := p.ParseBlockStmt(token.Else)

	var elseStmt node.Stmt
	if p.Token.Token == token.Else {
		elseStmt = p.ParseElse(true)
	} else {
		p.ExpectSemi()
	}
	return &node.IfStmt{
		IfPos: pos,
		Init:  init,
		Cond:  cond,
		Body:  body,
		Else:  elseStmt,
	}
}

func (p *Parser) ParseTryStmt() node.Stmt {
	if p.Trace {
		defer untracep(tracep(p, "TryStmt"))
	}
	pos := p.Expect(token.Try)
	body := p.ParseBlockStmt(token.Catch, token.Finally)
	var catchStmt *node.CatchStmt
	var finallyStmt *node.FinallyStmt
	if p.Token.Token == token.Catch {
		catchStmt = p.ParseCatchStmt()

		if p.Token.Token == token.Finally {
			finallyStmt = p.ParseFinallyStmt()
		}
	} else {
		finallyStmt = p.ParseFinallyStmt()
	}

	p.ExpectSemi()
	return &node.TryStmt{
		TryPos:  pos,
		Catch:   catchStmt,
		Finally: finallyStmt,
		Body:    body,
	}
}

func (p *Parser) ParseCatchStmt() *node.CatchStmt {
	if p.Trace {
		defer untracep(tracep(p, "CatchStmt"))
	}
	pos := p.Expect(token.Catch)
	var ident *node.IdentExpr
	if p.Token.Token == token.Ident {
		ident = p.ParseIdent()
	}
	body := p.ParseBlockStmt(token.Finally)
	return &node.CatchStmt{
		CatchPos: pos,
		Ident:    ident,
		Body:     body,
	}
}

func (p *Parser) ParseFinallyStmt() *node.FinallyStmt {
	if p.Trace {
		defer untracep(tracep(p, "FinallyStmt"))
	}
	pos := p.Expect(token.Finally)
	body := p.ParseBlockStmt()
	return &node.FinallyStmt{
		FinallyPos: pos,
		Body:       body,
	}
}

// ParseIncludeStmt parses the `include` statement. It is written like a call —
// the parentheses are REQUIRED (a bare `include "x"` is not valid Gad) and the
// argument list is parsed by ParseCall, so it reuses the call grammar (multiple
// args, trailing comma, spanning lines). Every argument must be a string literal
// (the source paths):
//
//	include ("path.gad")               // one file
//	include ("a.gad", "b.gad", …)      // several, in order
func (p *Parser) ParseIncludeStmt() node.Stmt {
	if p.Trace {
		defer untracep(tracep(p, "Include"))
	}
	pos := p.Token.Pos
	ident := node.EIdent("include", pos)
	p.Next()

	if p.Token.Token != token.LParen {
		p.ErrorExpected(p.Token.Pos, "'(' (include requires parentheses)")
		p.advance(stmtStart)
		return &node.BadStmt{From: pos, To: p.Token.Pos}
	}

	c := p.ParseCall(ident)
	stmt := &node.IncludeStmt{
		IncludePos: pos,
		LParen:     c.LParen,
		RParen:     c.RParen,
		NamedArgs:  c.NamedArgs,
	}
	for _, a := range c.Args.Values {
		if s, ok := a.(*node.StrLit); ok {
			stmt.Paths = append(stmt.Paths, s)
		} else {
			p.Error(a.Pos(), "include path must be a string literal")
		}
	}

	if len(stmt.Paths) == 0 {
		p.ErrorExpected(pos, "include path")
	}
	p.ExpectSemi()
	return stmt
}

func (p *Parser) ParseThrowStmt() node.Stmt {
	if p.Trace {
		defer untracep(tracep(p, "Throw"))
	}
	pos := p.Expect(token.Throw)
	expr := p.ParseExpr()
	p.ExpectSemi()
	return &node.ThrowStmt{
		ThrowPos: pos,
		Expr:     expr,
	}
}

func (p *Parser) ParseThrowExpr() *node.ThrowExpr {
	if p.Trace {
		defer untracep(tracep(p, "ThrowExpr"))
	}
	pos := p.Expect(token.Throw)
	expr := p.ParseExpr()
	return &node.ThrowExpr{
		ThrowPos: pos,
		Expr:     expr,
	}
}

func (p *Parser) ParseScopedBlockStmt() *node.BlockStmt {
	if p.Trace {
		defer untracep(tracep(p, "ScopedBlockStmt"))
	}

	return p.ParseBlockStmt()
}

// parseComprehensionClauses parses one or more `for k, v in iter` / `if cond`
// clauses, stopping at the given end token.
func (p *Parser) parseComprehensionClauses() []*node.ComprehensionClause {
	if p.Trace {
		defer untracep(tracep(p, "ComprehensionClauses"))
	}

	var clauses []*node.ComprehensionClause
	for {
		p.SkipSpace()
		switch p.Token.Token {
		case token.For:
			p.Next()
			p.SkipSpace()
			cl := &node.ComprehensionClause{For: true}
			first := p.ParseIdent()
			p.SkipSpace()
			if p.Token.Token == token.Comma {
				p.Next()
				p.SkipSpace()
				cl.Key = first
				cl.Value = p.ParseIdent()
			} else {
				cl.Value = first
			}
			p.SkipSpace()
			p.Expect(token.In)
			p.SkipSpace()
			cl.Iterable = p.ParseExpr()
			clauses = append(clauses, cl)
		case token.If:
			p.Next()
			p.SkipSpace()
			clauses = append(clauses, &node.ComprehensionClause{Cond: p.ParseExpr()})
		default:
			return clauses
		}
	}
}

func (p *Parser) ParseDeferStmt() node.Stmt {
	if p.Trace {
		defer untracep(tracep(p, "DeferStmt"))
	}

	var (
		variant = node.DeferAlways
		block   bool
	)
	switch p.Token.Token {
	case token.DeferOk:
		variant = node.DeferOnOk
	case token.DeferErr:
		variant = node.DeferOnErr
	case token.Deferb:
		block = true
	case token.DeferbOk:
		variant, block = node.DeferOnOk, true
	case token.DeferbErr:
		variant, block = node.DeferOnErr, true
	}
	pos := p.Token.Pos
	p.Next()
	p.SkipSpace()

	stmt := &node.DeferStmt{DeferPos: pos, Variant: variant, Block: block}
	if p.Token.Token == token.LBrace {
		stmt.Body = p.ParseBlockStmt()
	} else {
		// Shortcut form `defer Expr`: an expression/call runs as the handler;
		// an assignment or increment/decrement (`defer x += 1`, `defer i++`)
		// becomes a single braceless statement.
		switch st := p.ParseSimpleStmt(false).(type) {
		case *node.ExprStmt:
			stmt.Call = st.Expr
		case *node.FuncStmt:
			stmt.Call = st.Func
		default:
			stmt.Body = &node.BlockStmt{Stmts: node.Stmts{st}}
			stmt.Inline = true
		}
	}
	p.ExpectSemi()
	return stmt
}

// ParseWithStmt parses a `with` context-manager statement:
//
//	with Resource { ... }
//	with Resource as IDENT { ... }
//	with IDENT = Resource { ... }
//	with IDENT := Resource { ... }
//
// The `with Resource [as IDENT]: Value` expression form may also appear here as a
// statement (returning an ExprStmt wrapping a WithExpr).
func (p *Parser) ParseWithStmt() node.Stmt {
	if p.Trace {
		defer untracep(tracep(p, "WithStmt"))
	}
	pos := p.Token.Pos
	p.Next()
	p.SkipSpace()

	// inHeader stops `Resource(...)` immediately before the body `{` from being
	// parsed as a `name(params) { body }` function definition.
	outerHeader := p.inHeader
	p.inHeader = true

	expr := p.ParseExpr()
	p.SkipSpace()

	// Assign / define forms: `with IDENT = Resource` / `with IDENT := Resource`.
	if p.Token.Token == token.Assign || p.Token.Token == token.Define {
		ident, ok := expr.(*node.IdentExpr)
		if !ok {
			p.inHeader = outerHeader
			p.Error(expr.Pos(), "with: assignment target must be an identifier")
			return &node.BadStmt{From: pos, To: p.Token.Pos}
		}
		bind := node.WithBindAssign
		if p.Token.Token == token.Define {
			bind = node.WithBindDefine
		}
		p.Next()
		p.SkipSpace()
		resource := p.ParseExpr()
		p.SkipSpace()
		p.inHeader = outerHeader
		body := p.ParseBlockStmt()
		p.ExpectSemi()
		return &node.WithStmt{WithPos: pos, Bind: bind, Ident: ident, Resource: resource, Body: body}
	}

	// Optional `as IDENT`.
	var ident *node.IdentExpr
	bind := node.WithBindNone
	if p.Token.Token == token.Ident && p.Token.Literal == "as" {
		p.Next()
		p.SkipSpace()
		ident = p.ParseIdent()
		p.SkipSpace()
		bind = node.WithBindAs
	}

	// Expression form used as a statement: `with Resource [as IDENT]: Value`.
	if p.Token.Token == token.Colon {
		colon := p.Token.Pos
		p.Next()
		p.SkipSpace()
		p.inHeader = outerHeader
		value := p.ParseExpr()
		p.ExpectSemi()
		return &node.ExprStmt{Expr: &node.WithExpr{
			WithPos: pos, Resource: expr, Ident: ident, ColonPos: colon, Value: value,
		}}
	}

	p.inHeader = outerHeader
	body := p.ParseBlockStmt()
	p.ExpectSemi()
	return &node.WithStmt{WithPos: pos, Bind: bind, Ident: ident, Resource: expr, Body: body}
}

// ParseWithExpr parses the `with` expression forms:
//
//	with Resource [as IDENT]: Value   // enters, yields Value
//	with Resource [as IDENT] { Body }  // enters, runs Body, yields Resource
func (p *Parser) ParseWithExpr() node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "WithExpr"))
	}
	pos := p.Expect(token.With)
	p.SkipSpace()

	// inHeader stops `Resource(...)` immediately before a body `{` from being
	// parsed as a `name(params) { body }` function definition.
	outerHeader := p.inHeader
	p.inHeader = true
	resource := p.ParseExpr()
	p.SkipSpace()

	var ident *node.IdentExpr
	if p.Token.Token == token.Ident && p.Token.Literal == "as" {
		p.Next()
		p.SkipSpace()
		ident = p.ParseIdent()
		p.SkipSpace()
	}

	// Block form: `with Resource [as IDENT] { Body }` yields the resource.
	if p.Token.Token == token.LBrace {
		p.inHeader = outerHeader
		body := p.ParseBlockStmt()
		return &node.WithExpr{WithPos: pos, Resource: resource, Ident: ident, Body: body}
	}

	p.inHeader = outerHeader
	colon := p.Expect(token.Colon)
	p.SkipSpace()
	value := p.ParseExpr()
	return &node.WithExpr{WithPos: pos, Resource: resource, Ident: ident, ColonPos: colon, Value: value}
}

func (p *Parser) ParseMatchExpr() node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "MatchExpr"))
	}

	matchPos := p.Expect(token.Match)
	// the subject no longer requires parentheses; `(subject)` still parses as a
	// parenthesized expression. An expression never consumes a following `{`,
	// so it terminates naturally at the match block.
	//
	// `match { … }` — a `{` immediately after `match` means NO subject: it is
	// sugar for `match true { … }`, so the arm conditions act as a multi-branch
	// conditional (the first truthy arm wins). Expr stays nil; the compiler
	// supplies `true`. To match against a dict-literal subject, parenthesize it:
	// `match ({…}) { … }`.
	p.SkipSpace()
	var subject node.Expr
	if p.Token.Token != token.LBrace {
		subject = p.ParseExpr()
		p.SkipSpace()
	}
	lbrace := p.Expect(token.LBrace)

	m := &node.MatchExpr{MatchPos: matchPos, Expr: subject, LBrace: lbrace}

	// ARMS are separated by `;` or a new line (both are Semicolon tokens);
	// CONDITIONS within an arm are separated by `,` (a trailing comma may precede
	// a new line so a long condition list wraps). A `,` no longer separates arms.
	skipArmSeps := func() {
		for {
			p.SkipSpace()
			if p.Token.Token == token.Semicolon {
				p.Next()
				continue
			}
			return
		}
	}

	skipArmSeps()
	for p.Token.Token != token.RBrace && p.Token.Token != token.EOF {
		arm := &node.MatchArm{}
		if p.Token.Token == token.Else {
			arm.ElsePos = p.Token.Pos
			p.Next()
		} else {
			// one or more conditions separated by `,`, collected until the arm
			// terminator (`:` for a value, `{` for a block). A trailing comma lets
			// the list continue on the next line.
			for {
				arm.Conds = append(arm.Conds, p.ParseExpr())
				p.SkipSpace()
				if p.Token.Token != token.Comma {
					break
				}
				p.Next() // consume `,`
				p.SkipSpace()
			}
		}
		p.SkipSpace()

		switch p.Token.Token {
		case token.Colon:
			p.Next()
			p.SkipSpace()
			arm.Result = p.ParseExpr()
		case token.LBrace:
			arm.Body = p.ParseBlockStmt()
		default:
			p.ErrorExpected(p.Token.Pos, "':' or '{'")
			return m
		}

		m.Arms = append(m.Arms, arm)
		skipArmSeps()
	}

	m.RBrace = p.Expect(token.RBrace)

	// `else` may not be the only arm
	if len(m.Arms) == 1 && m.Arms[0].IsElse() {
		p.Error(matchPos, "match: `else` arm requires at least one preceding arm")
	}
	return m
}

func (p *Parser) ParseBlockStmt(ends ...token.Token) *node.BlockStmt {
	if p.Trace {
		defer untracep(tracep(p, "BlockStmt"))
	}

	stmt := &node.BlockStmt{}

	if p.Token.Token == token.MixedCodeEnd {
		mce := &node.CodeEndStmt{
			Lit:         ast.Literal{Value: p.Token.Literal, Pos: p.Token.Pos},
			RemoveSpace: RemoveSpaces(p.Token),
		}
		p.Next()
		stmt.Stmts.Append(mce)
		stmt.LBrace.Pos = mce.Pos()

		defer func() {
			if _, ok := stmt.Stmts[1].(*node.CodeBeginStmt); ok {
				stmt.LBrace.Value = "{"
				stmt.Stmts = stmt.Stmts[2:]
				stmt.RBrace.Value = "}"
			}
		}()
	} else {
		stmt.LBrace = p.ExpectLit(token.LBrace)
	}

	stmt.Stmts.Append(p.ParseStmtList(ends...)...)

	if stmt.LBrace.Value == "{" || !p.IsToken(ends...) {
		stmt.RBrace = p.ExpectLit(token.RBrace)
	}

	return stmt
}

func (p *Parser) parseHeaderStmt(forIn bool) (stmt node.Stmt) {
	p.inHeader = true
	stmt = p.ParseSimpleStmt(forIn)
	p.inHeader = false
	return
}

func (p *Parser) ParseIfHeader() (init node.Stmt, cond node.Expr) {
	if p.Token.Token.IsBlockStart() {
		p.Error(p.Token.Pos, "missing condition in if statement")
		cond = &node.BadExpr{From: p.Token.Pos, To: p.Token.Pos}
		return
	}

	outer := p.ExprLevel
	p.ExprLevel = -1
	if p.Token.Token == token.Semicolon {
		p.Error(p.Token.Pos, "missing init in if statement")
		return
	}

	init = p.parseHeaderStmt(false)

	var condStmt node.Stmt
	switch p.Token.Token {
	case token.LBrace, token.MixedCodeEnd, p.BlockStart:
		condStmt = init
		init = nil
	case token.Semicolon:
		p.Next()
		condStmt = p.parseHeaderStmt(false)
	default:
		p.Error(p.Token.Pos, "missing condition in if statement")
	}

	if condStmt != nil {
		cond = p.MakeExpr(condStmt, "boolean expression")
	}
	if cond == nil {
		cond = &node.BadExpr{From: p.Token.Pos, To: p.Token.Pos}
	}
	p.ExprLevel = outer
	return
}

func (p *Parser) MakeExpr(s node.Stmt, want string) node.Expr {
	if s == nil {
		return nil
	}

	if es, isExpr := s.(*node.ExprStmt); isExpr {
		return es.Expr
	}

	found := "simple statement"
	if _, isAss := s.(*node.AssignStmt); isAss {
		found = "assignment"
	}
	p.Error(s.Pos(), fmt.Sprintf("expected %s, found %s", want, found))
	return &node.BadExpr{From: s.Pos(), To: p.safePos(s.End())}
}

func (p *Parser) ParseReturn() (ret node.Return) {
	ret.ReturnPos = p.Token.Pos
	p.Expect(token.Return)

	if p.Token.Token != token.Semicolon && p.Token.Token != token.RBrace {
		lbpos := p.Token.Pos

		if ret.Assign = p.Token.Token == token.Assign; ret.Assign {
			p.Next()
		}

		ret.Result = p.ParseExpr()

		if ret.Assign {
			if _, ok := ret.Result.(*node.IdentExpr); !ok {
				p.Error(ret.Result.Pos(), fmt.Sprintf("expected *Ident, found %T", ret.Result))
			}
		}

		if p.Token.Token != token.Comma {
			goto done
		}
		// if the next token is a comma, treat it as multi return so put
		// expressions into a slice and replace x expression with an ArrayExpr.
		elements := make([]node.Expr, 1, 2)
		elements[0] = ret.Result
		for p.Token.Token == token.Comma {
			p.Next()
			ret.Result = p.ParseExpr()
			elements = append(elements, ret.Result)
		}
		ret.Result = &node.ArrayExpr{
			Elements: elements,
			LBrack:   lbpos,
			RBrack:   ret.Result.End(),
		}
	}
done:
	return
}

func (p *Parser) ParseReturnStmt() node.Stmt {
	if p.Trace {
		defer untracep(tracep(p, "ReturnStmt"))
	}
	defer p.ExpectSemi()
	return &node.ReturnStmt{Return: p.ParseReturn()}
}

func (p *Parser) ParseReturnExpr() node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "ReturnExpr"))
	}
	return &node.ReturnExpr{Return: p.ParseReturn()}
}

func (p *Parser) ParseSimpleStmt(forIn bool) node.Stmt {
	if p.Trace {
		defer untracep(tracep(p, "SimpleStmt"))
	}

	// In a for-in header (`for x in y`), the top-level `in` is the for-in
	// separator, not the membership operator. Suppress it while parsing the LHS;
	// parentheses reset it (see ParseParemExpr).
	p.noInOp = forIn
	x := p.ParseExprList()
	p.noInOp = false

	switch p.Token.Token {
	case token.Assign, token.Define: // assignment statement
		pos, tok := p.Token.Pos, p.Token.Token
		p.Next()
		y := p.ParseExprList()
		// `Target = a, b, *rest` (a single target) is shorthand for
		// `Target = [a, b, *rest]`. Multiple targets (`a, b = 1, 2`) still
		// destructure and are left untouched.
		if len(x) == 1 && len(y) > 1 {
			y = []node.Expr{&node.ArrayExpr{Elements: y}}
		}
		return &node.AssignStmt{
			LHS:      x,
			RHS:      y,
			Token:    tok,
			TokenPos: pos,
		}
	case token.In:
		if forIn {
			p.Next()
			y := p.ParseExpr()

			var key, value *node.IdentExpr
			var ok bool
			switch len(x) {
			case 1:
				key = node.EEmptyIdent(x[0].Pos())

				value, ok = x[0].(*node.IdentExpr)
				if !ok {
					p.ErrorExpected(x[0].Pos(), "identifier")
					value = node.EEmptyIdent(x[0].Pos())
				}
			case 2:
				key, ok = x[0].(*node.IdentExpr)
				if !ok {
					p.ErrorExpected(x[0].Pos(), "identifier")
					key = node.EEmptyIdent(x[0].Pos())
				}
				value, ok = x[1].(*node.IdentExpr)
				if !ok {
					p.ErrorExpected(x[1].Pos(), "identifier")
					value = node.EEmptyIdent(x[1].Pos())
				}
				// TODO: no more than 2 idents
			}
			return &node.ForInStmt{
				Key:      key,
				Value:    value,
				Iterable: y,
			}
		}
	}

	if len(x) > 1 {
		p.ErrorExpected(x[0].Pos(), "1 expression")
		// continue with first expression
	}

	switch p.Token.Token {
	case token.Define,
		token.AddAssign, token.SubAssign, token.MulAssign, token.QuoAssign,
		token.RemAssign, token.AndAssign, token.OrAssign, token.XorAssign,
		token.ShlAssign, token.ShrAssign, token.AndNotAssign,
		token.TripleLessAssign, token.TripleGreaterAssign, token.DoubleModAssign,
		token.NullichAssign, token.LOrAssign, token.PowAssign,
		token.AbsentAssign, token.NoCoalesceAssign,
		token.IncAssign, token.DecAssign:
		pos, tok := p.Token.Pos, p.Token.Token
		p.Next()
		// `Target OP a, b, *rest` (a single target, any compound operator) is
		// shorthand for `Target OP [a, b, *rest]`: gather the comma-separated
		// right-hand values into a single array (spreads inside still flatten).
		// This is what makes `a ++= 2, 3` equivalent to `a ++= [2, 3]`.
		list := p.ParseExprList()
		rhs := list
		if len(list) > 1 {
			rhs = []node.Expr{&node.ArrayExpr{Elements: list}}
		}
		return &node.AssignStmt{
			LHS:      []node.Expr{x[0]},
			RHS:      rhs,
			Token:    tok,
			TokenPos: pos,
		}
	case token.Inc, token.Dec:
		// increment or decrement statement
		s := &node.IncDecStmt{Expr: x[0], Token: p.Token.Token, TokenPos: p.Token.Pos}
		p.Next()
		return s
	default:
		if len(x) == 1 {
			if f, _ := x[0].(*node.FuncExpr); f != nil {
				return &node.FuncStmt{Func: f}
			}
		}
	}

	return &node.ExprStmt{Expr: x[0]}
}

func (p *Parser) ParseExprList() (list []node.Expr) {
	if p.Trace {
		defer untracep(tracep(p, "ExpressionList"))
	}

	list = append(list, p.parseExprListElement())
	for p.Token.Token == token.Comma {
		p.Next()
		list = append(list, p.parseExprListElement())
	}
	return
}

// parseExprListElement parses one element of an expression list, accepting a
// leading `*expr` as an ArgVarLit. In an assignment left side this is a trailing
// `*rest` array-destructuring target (`a, b, *rest = src`); elsewhere it is the
// usual spread element.
func (p *Parser) parseExprListElement() node.Expr {
	if p.Token.Token == token.Mul {
		pos := p.Token.Pos
		p.Next()
		p.SkipSpace()
		return &node.ArgVarLit{TokenPos: pos, Value: p.ParseExpr()}
	}
	return p.ParseExpr()
}

func (p *Parser) ParseDictElementLit() *node.DictElementLit {
	if p.Trace {
		defer untracep(tracep(p, "DictElementLit"))
	}

	pos := p.Token.Pos
	doc := p.leadComment

	// spread/merge element: `*expr`
	if p.Token.Token == token.Mul {
		p.Next()
		p.SkipSpace()
		return &node.DictElementLit{Spread: p.ParseExpr()}
	}

	var key node.Expr

	if isPrimiteValue(p.Token.Token) {
		key = p.ParseLiteral()
	} else {
		switch p.Token.Token {
		case token.LBrack:
			key = p.ParseSingleParemExpr(token.LBrack, token.RBrack)
		default:
			if p.Token.Token.IsKeyword() {
				key = &node.StrLit{ValuePos: pos, Literal: strconv.Quote(p.Token.Literal)}
				p.Next()
			} else {
				p.ErrorExpected(pos, "map key")
			}
		}
	}

	var (
		colonPos  source.Pos
		valueExpr node.Expr
	)

	switch p.Token.Token {
	case token.LParen:
		valueExpr = p.ParseDictElementLitFunc()
	case token.LBrack:
		// `key[T …](…)` is a method shorthand with type parameters; otherwise a
		// `[…]` here is a syntax error handled by the default (expects ':').
		if p.peekTypeParamsAfterLBrack() {
			valueExpr = p.ParseDictElementLitFunc()
		} else {
			colonPos = p.Expect(token.Colon)
			valueExpr = p.ParseExpr()
		}
	case token.LBrace:
		valueExpr = p.ParseDictLit()
	default:
		colonPos = p.Expect(token.Colon)
		valueExpr = p.ParseExpr()
	}

	return &node.DictElementLit{
		Key:      key,
		ColonPos: colonPos,
		Value:    valueExpr,
		Doc:      doc,
	}
}

func (p *Parser) ParseDictElementLitFunc() *node.FuncDefLit {
	return p.ParseFuncDefLit(token.Colon)
}

func (p *Parser) ParseFuncDefLit(colon token.Token) *node.FuncDefLit {
	e := &node.FuncDefLit{}

	// optional type parameters preceding the parameter list: `[T number](v T)`.
	var typeParams []*node.TypedIdentExpr
	if p.Token.Token == token.LBrack {
		typeParams = p.parseTypeParams()
	}

	paren := p.ParseParemExpr(token.LParen, token.RParen)

	// the optional "<ret>" list precedes the closure ':'/'=>' or the '{' block.
	returnTypes := p.ParseFuncReturnTypes()

	if p.Token.Token == colon {
		c := p.ParseClosureExpr(colon, paren.ToMultiParenExpr())
		c.TypeParams = typeParams
		c.Return = returnTypes
		e.Expr = c
	} else {
		params, err := paren.ToMultiParenExpr().ToFuncParams()

		if err != nil {
			p.Error(err.Pos(), err.Error())
		}

		p.ExprLevel++
		body := p.ParseBlockStmt()
		p.ExprLevel--

		e.Expr = &node.FuncExpr{
			Type: &node.FuncType{
				FuncHeader: node.FuncHeader{TypeParams: typeParams, Params: params, Return: returnTypes},
			},
			Body: body,
		}
	}

	return e
}

func (p *Parser) ParseDictLit() node.Expr {
	if p.Trace {
		defer untracep(tracep(p, "DictExpr"))
	}

	lbrace := p.Expect(token.LBrace)
	p.ExprLevel++

	var elements []*node.DictElementLit
	for p.Token.Token != token.RBrace && p.Token.Token != token.EOF {
		elements = append(elements, p.ParseDictElementLit())

		// dict comprehension: `{k1: v1, [ke]: ve, ... for x in it if cond}` (the
		// `for` may start on a new line after the last element).
		if p.atComprehensionFor() {
			clauses := p.parseComprehensionClauses()
			p.ExprLevel--
			rbrace := p.Expect(token.RBrace)
			return &node.DictComprehension{
				LBrace:   lbrace,
				Elements: elements,
				Clauses:  clauses,
				RBrace:   rbrace,
			}
		}

		if !p.AtCommaOrNewLine("map literal", token.RBrace) {
			break
		}
		p.Next()
	}

	p.ExprLevel--
	rbrace := p.Expect(token.RBrace)
	return &node.DictExpr{
		LBrace:   lbrace,
		RBrace:   rbrace,
		Elements: elements,
	}
}

// keywordStrLit returns a Str key for the current token when it is a keyword
// used as a bare name in a key position (`class`, `if`, `false`, `met`, …),
// advancing past it; otherwise it returns nil so the caller parses the key
// normally.
func (p *Parser) keywordStrLit() node.Expr {
	if p.Token.Token.IsKeyword() {
		lit := &node.StrLit{ValuePos: p.Token.Pos, Literal: strconv.Quote(p.Token.Literal)}
		p.Next()
		return lit
	}
	return nil
}

func (p *Parser) ParseKeyValueLit() *node.KeyValueLit {
	if p.Trace {
		defer untracep(tracep(p, "ParseKeyValueLit"))
	}

	p.SkipSpace()

	p.Expect(token.LBrack)

	keyExpr := p.keywordStrLit()
	if keyExpr == nil {
		keyExpr = p.ParsePrimaryExpr()
	}
	var valueExpr node.Expr

	p.SkipSpace()

	switch {
	case p.Token.Token == token.Ident || p.structuralTypeHere():
		if ident, _ := keyExpr.(*node.IdentExpr); ident != nil {
			keyExpr = &node.TypedIdentExpr{
				Ident: ident,
				Type:  p.ParseTypes(),
			}
		}
	case p.Token.Token == token.RParen:
		// is func or closure
		valueExpr = p.ParseFuncDefLit(token.Lambda)
		goto done
	}

	p.Expect(token.Assign)
	valueExpr = p.ParseExpr()

done:
	p.SkipSpace()
	p.Expect(token.RBrack)

	return &node.KeyValueLit{
		Key:   keyExpr,
		Value: valueExpr,
	}
}

func (p *Parser) ParseKeyValuePairLit(endToken token.Token) *node.KeyValuePairLit {
	if p.Trace {
		defer untracep(tracep(p, "ParseKeyValuePairLit"))
	}

	p.SkipSpace()

	keyExpr := p.keywordStrLit()
	if keyExpr == nil {
		keyExpr = p.ParsePrimitiveOperand()
	}
	var (
		valueExpr node.Expr
		colon     bool
		nullable  bool
	)
	if _, ok := keyExpr.(*node.IdentExpr); ok && p.Token.Token == token.Question {
		// `x? T = v`: a named param that takes nil too
		nullable = true
		p.Next()
		p.SkipSpace()
		if !p.isTypeStart() {
			p.ErrorExpected(p.Token.Pos, "type")
		}
	}

	switch p.Token.Token {
	case token.Comma, endToken:
	case token.Colon:
		// `name:key` rename mapping used by dict-destructuring targets.
		p.Next()
		p.SkipSpace()
		valueExpr = p.ParseExpr()
		colon = true
	case token.LParen:
		valueExpr = p.ParseFuncDefLit(token.Lambda)
	case token.LBrace:
		var tok PToken
		tok.Token = token.Func
		valueExpr = p.ParseFuncExprT(tok)
	// An ident is the key's type; `[]…` and `<(…` are it too (structuralTypeHere),
	// where the expression parser would otherwise read an index or a comparison.
	// `*T` after a key is a pointer type (a key followed by `*` means nothing
	// else).
	case token.Ident, token.LBrack, token.Less, token.Mul:
		if p.Token.Token == token.Ident || (p.Token.Token == token.Mul && p.isTypeStart()) || p.structuralTypeHere() {
			if ident, _ := keyExpr.(*node.IdentExpr); ident != nil {
				keyExpr = &node.TypedIdentExpr{
					Ident: ident,
					Type:  p.ParseTypes(),

					Nullable: nullable,
				}
			}
			switch p.Token.Token {
			case token.Comma, endToken:
				goto done
			}
		}
		fallthrough
	default:
		if p.Token.IsSpace() && p.PeekNoSpace().Token == token.Assign {
			p.SkipSpace()
		}

		if p.Token.Token == token.Assign {
			p.Next()
			p.SkipSpace()
			valueExpr = p.ParseExpr()
		}
	}
done:
	return &node.KeyValuePairLit{
		Key:   keyExpr,
		Value: valueExpr,
		Colon: colon,
	}
}

func (p *Parser) ParseKeyValueArrayLitAt(lbrace source.Pos, rbraceToken token.Token) *node.KeyValueArrayLit {
	p.ExprLevel++
	var elements []node.Expr

	for p.Token.Token != rbraceToken && p.Token.Token != token.EOF {
		switch p.Token.Token {
		case token.Pow:
			// `**expr` merges another named source. It may appear anywhere and more
			// than once (`(;a=1, **d1, b=2, **d2)`); the grammar stays permissive
			// and the func-header conversion (ToFuncParams) rejects multiple/
			// non-trailing spreads for parameter lists.
			pos := p.Expect(token.Pow)
			elements = append(elements, &node.NamedArgVarLit{
				TokenPos: pos,
				Value:    p.ParseExpr(),
			})
		case token.LBrack:
			elements = append(elements, p.ParseKeyValueLit())
		default:
			elements = append(elements, p.ParseKeyValuePairLit(rbraceToken))
		}

		if !p.AtCommaOrNewLine("keyValueArray literal", rbraceToken) {
			break
		}
		p.Next()
	}

	p.ExprLevel--

	p.SkipSpace()

	if p.Token.Token != rbraceToken {
		p.Expect(rbraceToken)
	}
	rbrace := p.Token.Pos
	return &node.KeyValueArrayLit{
		LParen:   lbrace,
		RParen:   rbrace,
		Elements: elements,
	}
}

func (p *Parser) ParseKeyValueArrayLit(lbrace source.Pos) *node.KeyValueArrayLit {
	if p.Trace {
		defer untracep(tracep(p, "ParseKeyValueArrayLit"))
	}

	p.Expect(token.Semicolon)
	kva := p.ParseKeyValueArrayLitAt(lbrace, token.RParen)
	p.Expect(token.RParen)
	return kva
}

func (p *Parser) ParseExportStmt() (stmt *node.ExportStmt) {
	if p.Trace {
		defer untracep(tracep(p, "Export"))
	}

	doc := p.leadComment
	stmt = &node.ExportStmt{
		TokenPos: p.Expect(token.Export),
		Doc:      doc,
	}

	if p.Failed() {
		return
	}

	p.SkipSpace()

	// `export class/mixin/interface/type [Name] { … }` (and `export type NAME
	// <T1|T2>`) — contextual declaration keywords (ordinary identifiers
	// otherwise, handled by the switch's default).
	if p.Token.Token == token.Ident {
		switch {
		case p.Token.Literal == "type" && p.isTypeUnionDeclStart():
			// export type NAME <T1|T2|…> — like `const NAME = type <…>; export NAME`.
			tokPos := p.Token.Pos
			p.Next() // consume `type`
			name := p.ParseIdent()
			p.Expect(token.Less)
			types := p.ParseTypes()
			if len(types) == 0 {
				p.Error(p.Token.Pos, "expected a type after `type "+name.Name+" <`")
			}
			p.Expect(token.Greater)
			union := &node.TypeUnionExpr{TypePos: tokPos, Types: types, Decl: true, Meta: p.takeMeta()}
			p.declExport(stmt, name, p.newConstDecl(name, union))
			return
		case p.Token.Literal == "type" && p.isDeclBodyStart():
			// export type Name { … } — a marker/static type.
			typeTok := p.Token
			p.Next()
			name := p.parseDeclExportName("type")
			if name == nil {
				return
			}
			cls := p.parseClassBody(PToken{TokenLit: typeTok.TokenLit}, name)
			if cls != nil {
				cls.Static = true
				cls.Doc = doc
			}
			p.declExport(stmt, name, &node.TypeDeclStmt{TypeLitExpr: *cls})
			return
		case (p.Token.Literal == "class" || p.Token.Literal == "mixin") && p.isDeclBodyStart():
			kw := token.Class
			if p.Token.Literal == "mixin" {
				kw = token.Mixin
			}
			classTok := p.expectContextualKeyword(kw)
			name := p.parseDeclExportName(kw.String())
			if name == nil {
				return
			}
			cls := p.parseClassBody(classTok, name)
			if cls != nil {
				cls.Doc = doc
			}
			p.declExport(stmt, name, &node.TypeDeclStmt{TypeLitExpr: *cls})
			return
		case p.Token.Literal == "type" && p.isTypedDictStart(true):
			// export type NAME dict[K, V] — a typed dict type (issue #19)
			td := &node.TypedDictTypeStmt{Doc: doc}
			td.TypedDictTypeExpr = *p.parseTypedDictType()
			if p.Failed() {
				return
			}
			p.declExport(stmt, td.Name, td)
			return
		case p.Token.Literal == "type" && p.isTypedArrayDeclStart():
			// export type NAME []… — a typed array type.
			ta, _ := p.parseTypedArrayTypeStmt().(*node.TypedArrayTypeStmt)
			if ta == nil || p.Failed() {
				return
			}
			ta.Doc = doc
			p.declExport(stmt, ta.NameExpr, ta)
			return
		case p.isContractDeclStart():
			c := p.parseContractStmt()
			if c == nil || p.Failed() {
				return
			}
			c.Doc = doc
			p.declExport(stmt, c.NameExpr, c)
			return
		case p.Token.Literal == "interface" && p.isInterfaceDeclStart():
			meta := p.takeMeta() // before the body: a member must not steal it
			ifaceTok := p.expectContextualKeyword(token.Interface)
			if p.Token.Token != token.Ident {
				p.ErrorExpected(p.Token.Pos, "interface name")
				return
			}
			iface := p.parseInterfaceDecl(ifaceTok)
			if iface == nil {
				return
			}
			iface.Doc = doc
			iface.Meta = meta
			name, _ := iface.NameExpr.(*node.IdentExpr)
			p.declExport(stmt, name, &node.InterfaceStmt{InterfaceExpr: *iface})
			return
		}
	}

	switch p.Token.Token {
	case token.LBrack:
		stmt.KeyExpr = p.ParseSingleParemExpr(token.LBrack, token.RBrack)
	case token.LBrace:
		stmt.ValueExpr = p.ParseDictLit()
	case token.LParen:
		stmt.ValueExpr = p.ParseSingleParemExpr(token.LParen, token.RParen)
	case token.Func:
		// export func f() { … } — like `func f() { … }; export f`. A multi-
		// signature `func f { … }` parses as a func-with-methods. Its `[k=v,
		// …]` metadata, before `export`, is the func's.
		meta := p.takeMeta()
		s := p.ParseFuncExprT(p.ExpectToken(p.Token.Token))
		if p.Failed() {
			return
		}
		switch fe := s.(type) {
		case *node.FuncExpr:
			fe.Meta = meta
			name, _ := fe.Type.NameExpr.(*node.IdentExpr)
			if name == nil {
				p.Error(fe.Pos(), "export func requires a name")
				return
			}
			p.declExport(stmt, name, &node.FuncStmt{Func: fe})
		case *node.FuncWithMethodsExpr:
			fe.Meta = meta
			name, _ := fe.NameExpr.(*node.IdentExpr)
			if name == nil {
				p.Error(fe.Pos(), "export func requires a name")
				return
			}
			p.declExport(stmt, name, &node.FuncWithMethodsStmt{FuncWithMethodsExpr: *fe})
		default:
			p.Error(s.Pos(), "expected *FuncExpr | *FuncWithMethodsExpr")
		}
		return
	case token.Const:
		// export const NAME [= value] — like `const NAME = value; export NAME`,
		// read-only through the module too. The value is optional (a documentation
		// stub may omit it): without one, NAME is exported as it is.
		p.Expect(token.Const)
		stmt.Const = true
		name := p.ParseIdent()
		stmt.KeyExpr = name
		if p.Failed() {
			return
		}
		if p.Token.Token == token.Assign {
			p.Next()
			rhs := p.ParseExpr()
			if p.Failed() {
				return
			}
			p.declExport(stmt, name, p.newConstDecl(name, rhs))
		}
		return
	case token.Enum:
		// export enum Name { … } — like `enum Name { … }; export Name`.
		meta := p.takeMeta() // before the body: an item must not steal it
		enumTok := p.ExpectToken(token.Enum)
		if p.Token.Token != token.Ident {
			p.Error(p.Token.Pos, "export enum requires a name")
			return
		}
		name := p.ParseIdent()
		e := p.parseEnumBody(enumTok, name)
		if e == nil {
			return
		}
		e.Doc = doc
		e.Meta = meta
		p.declExport(stmt, name, &node.EnumStmt{EnumExpr: *e})
		return
	case token.Prop:
		// export prop name { … } / => … exports a Prop under its name; member
		// access on the module (m.name / m.name = x) then delegates to its
		// getter/setter. The `export prop name = init` assign form additionally
		// declares `var name = init` and synthesizes a read/write getter/setter
		// over it, so the export is a live binding: mutating m.name from outside
		// changes the module's `name`, and functions closing over it observe it.
		propTok := p.ExpectToken(token.Prop)
		prop := &node.PropExpr{PropToken: propTok.TokenLit}
		if p.Token.Token == token.Ident {
			prop.NameExpr = p.ParseIdent()
			switch p.Token.Token {
			case token.Period, token.LBrack:
				prop.NameExpr = p.ParseSimpleSelectorExpr(prop.NameExpr)
			}
		}
		if prop.NameExpr == nil {
			p.Error(propTok.Pos, "export prop requires a name")
			return
		}
		if p.Token.Token == token.Assign {
			// export prop name = init  (live read/write binding)
			name, _ := prop.NameExpr.(*node.IdentExpr)
			if name == nil {
				p.Error(prop.NameExpr.Pos(), "export prop = requires a simple name")
				return
			}
			eq := p.Expect(token.Assign)
			rhs := p.ParseExpr()
			if p.Failed() {
				return
			}
			stmt.Prelude = p.newVarDecl(name, rhs)
			prop.Methods = append(prop.Methods,
				p.newPropGetter(name),     // () => name
				p.newPropSetter(name, eq), // (val) { name = val }
			)
			prop.RBrace = rhs.End()
			stmt.KeyExpr = name
			stmt.ValueExpr = prop
		} else {
			// body / arrow form (read-only for `=>`), exported under its name
			e := p.parsePropBody(prop)
			if p.Failed() {
				return
			}
			stmt.KeyExpr = prop.NameExpr
			stmt.ValueExpr = e
		}
	default:
		stmt.KeyExpr = p.ParseLiteral()
		if ident, _ := stmt.KeyExpr.(*node.IdentExpr); ident != nil {
			// `export f[K, V](…) …`: its type parameters (issue #23)
			var typeParams []*node.TypedIdentExpr
			if p.Token.Token == token.LBrack && p.peekTypeParamsAfterLBrack() {
				typeParams = p.parseTypeParams()
			}
			if p.Token.Token == token.LParen {
				exp := p.ParseParenOrClosure(token.LParen, token.RParen)
				switch t := exp.(type) {
				case *node.ClosureExpr:
					// export f() => … — like `f := func() => …; export f`.
					fe := &node.FuncExpr{
						LambdaPos: t.Lambda.Pos,
						Type: &node.FuncType{
							FuncHeader: node.FuncHeader{NameExpr: ident, TypeParams: typeParams, Params: t.Params, Return: t.Return},
						},
						BodyExpr: t.Body,
					}
					p.declExport(stmt, ident, &node.FuncStmt{Func: fe})
					return
				case node.ToMultiParenConverter:
					if p.Token.Token == token.LBrace || p.Token.Token == token.Less {
						if params, err := t.ToMultiParenExpr().ToFuncParams(); err == nil {
							returnTypes := p.ParseFuncReturnTypes()
							block := p.ParseBlockStmt(token.RBrace)
							// export f() { … } — like `func f() { … }; export f`.
							fe := &node.FuncExpr{
								Type: &node.FuncType{
									FuncHeader: node.FuncHeader{Params: params, NameExpr: ident, TypeParams: typeParams, Return: returnTypes},
								},
								Body: block,
							}
							p.declExport(stmt, ident, &node.FuncStmt{Func: fe})
							return
						} else {
							return
						}
					} else {
						p.Error(exp.End(), "expected *FuncExpr | *ClosureExpr")
					}
				default:
					p.Error(exp.End(), "expected *FuncExpr | *ClosureExpr")
				}
			}
		}
	}

	if p.Failed() {
		return
	}

	if p.Token.Token == token.Assign {
		p.Next()
		rhs := p.ParseExpr()
		if p.Failed() {
			return
		}
		// `export NAME = EXPR` declares a real module local and exports its name
		// (like `const NAME = EXPR; export NAME`), so the binding is usable by the
		// rest of the module and reads as a read-only public value. A computed key
		// (`export [expr] = v`) keeps its inline form.
		if id, ok := stmt.KeyExpr.(*node.IdentExpr); ok {
			p.declExport(stmt, id, p.newConstDecl(id, rhs))
		} else {
			stmt.ValueExpr = rhs
		}
	}

	return
}

// propSetterParam is the synthetic setter parameter name for `export prop x =
// init`. It is `$`-prefixed so it can never collide with a user variable named
// like the prop (which would otherwise shadow the assignment target).
const propSetterParam = "$value"

// newVarDecl builds a `var name = init` declaration statement.
func (p *Parser) newVarDecl(name *node.IdentExpr, init node.Expr) node.Stmt {
	spec := node.NewValueSpec([]*node.IdentExpr{name}, []node.Expr{init})
	return node.SDecl(node.NewGenDecl(token.Var, name.Pos(), source.NoPos, source.NoPos, spec))
}

// newConstDecl builds a `const name = init` declaration statement.
func (p *Parser) newConstDecl(name *node.IdentExpr, init node.Expr) node.Stmt {
	spec := node.NewValueSpec([]*node.IdentExpr{name}, []node.Expr{init})
	return node.SDecl(node.NewGenDecl(token.Const, name.Pos(), source.NoPos, source.NoPos, spec))
}

// parseDeclExportName parses the required name of an `export <kw> Name …`
// declaration. A declaration export must be named (the name is what gets
// exported), so an anonymous form reports an error and returns nil.
func (p *Parser) parseDeclExportName(kw string) *node.IdentExpr {
	if p.Token.Token != token.Ident {
		p.Error(p.Token.Pos, "export "+kw+" requires a name")
		return nil
	}
	return p.ParseIdent()
}

// declExport wires an `export <decl>` so that it first declares a real
// module-local binding (prelude) and then exports only that name — i.e.
// `export class User { … }` behaves exactly like `class User { … }; export User`.
// The declaration is usable by the rest of the module and its doc comment
// documents the exported public API. name must be non-nil.
func (p *Parser) declExport(stmt *node.ExportStmt, name *node.IdentExpr, prelude node.Stmt) {
	stmt.Prelude = prelude
	stmt.KeyExpr = name
	stmt.ValueExpr = nil
}

// newPropGetter builds a getter method `() => name` reading the variable.
func (p *Parser) newPropGetter(name *node.IdentExpr) *node.FuncMethod {
	return &node.FuncMethod{
		LambdaPos: name.Pos(),
		BodyExpr:  node.EIdent(name.Name, name.Pos()),
	}
}

// newPropSetter builds a setter method `($value) { name = $value }` writing the
// variable.
func (p *Parser) newPropSetter(name *node.IdentExpr, pos source.Pos) *node.FuncMethod {
	param := node.ETypedIdent(node.EIdent(propSetterParam, pos))
	assign := node.SAssign(
		[]node.Expr{node.EIdent(name.Name, pos)},
		[]node.Expr{node.EIdent(propSetterParam, pos)},
		token.Assign, pos)
	return &node.FuncMethod{
		Params: node.FuncParams{Args: node.ArgsList{Values: []*node.TypedIdentExpr{param}}},
		Body:   node.SBlock(pos, pos, assign),
	}
}

func (p *Parser) Expect(token token.Token) source.Pos {
	return p.ExpectToken(token).Pos
}

// consumeLess consumes an opening `<`. When the scanner produced a `<<` (Shl)
// token from two adjacent opening brackets (the envelope of an array type plus a
// function header's own `<`, `[]<<(x int) <ret any>>|str>`), it splits it: one
// `<` is consumed here and the other is left as the current token. It is the
// mirror of expectGreater.
func (p *Parser) consumeLess() {
	if p.Token.Token == token.Shl {
		p.Token.Token = token.Less
		p.Token.Pos++
		p.Token.Literal = "<"
		return
	}
	p.Expect(token.Less)
}

// expectGreater consumes a closing `>`. When the scanner produced a `>>` (Shr)
// token from two adjacent closing brackets (e.g. `<(v) <int>>`), it splits it:
// one `>` is consumed here and the other is left as the current token.
func (p *Parser) expectGreater() source.Pos {
	// `>>` and `>>>` are single tokens the scanner made of the closers of nested
	// type brackets; peel one off and leave the rest.
	switch p.Token.Token {
	case token.Shr:
		pos := p.Token.Pos
		p.Token.Token = token.Greater
		p.Token.Pos = pos + 1
		p.Token.Literal = ">"
		return pos
	case token.TripleGreater:
		pos := p.Token.Pos
		p.Token.Token = token.Shr
		p.Token.Pos = pos + 1
		p.Token.Literal = ">>"
		return pos
	}
	return p.Expect(token.Greater)
}

func (p *Parser) ExpectLit(token token.Token) ast.Literal {
	lit := ast.Literal{
		Pos:   p.Token.Pos,
		Value: p.Token.Literal,
	}

	if p.Token.Token != token {
		p.ErrorExpected(lit.Pos, "'"+token.String()+"'")
	}
	p.Next()
	return lit
}

func (p *Parser) IsToken(toks ...token.Token) bool {
	for _, tok := range toks {
		if p.Token.Token == tok {
			return true
		}
	}
	return false
}

func (p *Parser) ExpectLits(toks ...token.Token) ast.Literal {
	lit := ast.Literal{
		Pos:   p.Token.Pos,
		Value: p.Token.Literal,
	}

	for _, tok := range toks {
		if p.Token.Token == tok {
			p.Next()
			return lit
		}
	}

	s := make([]string, len(toks))
	for i, tok := range toks {
		s[i] = tok.String()
	}

	p.ErrorExpected(lit.Pos, strings.Join(s, " | "))
	return lit
}

func (p *Parser) ExpectToken(token token.Token) (tok PToken) {
	tok = p.Token
	if tok.Token != token {
		p.ErrorExpected(tok.Pos, "'"+token.String()+"'")
	}
	p.Next()
	return
}

// expectContextualKeyword consumes the current token — a contextual keyword that
// the scanner emits as an identifier (`class` / `mixin` / `interface`) — and
// returns it as a PToken carrying kw, so downstream parsing that switches on the
// token (e.g. parseClassBody distinguishing class from mixin) sees the keyword it
// introduces. The caller has already checked the declaration shape.
func (p *Parser) expectContextualKeyword(kw token.Token) PToken {
	tok := p.Token
	tok.Token = kw
	p.Next()
	return tok
}

func (p *Parser) ExpectSemi() {
	switch p.Token.Token {
	case token.EOF:
	case token.RParen, token.RBrace, token.Else, token.MixedCodeEnd:
		// semicolon is optional before a closing ')' or '}'
	case token.Comma:
		// permit a ',' instead of a ';' but complain
		p.ErrorExpected(p.Token.Pos, "';'")
		fallthrough
	case token.Semicolon:
		p.Next()
	default:
		switch p.PrevToken.Token {
		case token.Else, p.BlockEnd, token.DotName, token.DotFile, token.IsMain, token.Module, token.Mod, token.Files,
			// a closing `>` ends a func-header value `<…>`; it is the previous
			// token at a statement boundary only in that case.
			token.Greater:
			return
		}
		p.ErrorExpected(p.Token.Pos, "';'")
		p.advance(stmtStart)
	}
}

func (p *Parser) advance(to map[token.Token]bool) {
	for ; p.Token.Token != token.EOF; p.Next() {
		if to[p.Token.Token] {
			if p.Token.Pos == p.syncPos && p.syncCount < 10 {
				p.syncCount++
				return
			}
			if p.Token.Pos > p.syncPos {
				p.syncPos = p.Token.Pos
				p.syncCount = 0
				return
			}
		}
	}
}

func (p *Parser) Error(pos source.Pos, msg string) {
	filePos := source.MustFilePosition(p.File, pos)
	n := len(p.Errors)
	if n > 0 && p.Errors[n-1].Pos.Line == filePos.Line {
		// discard errors reported on the same line
		return
	}
	if n > 10 {
		// too many errors; terminate early
		panic(bailout{})
	}
	p.Errors.Add(filePos, msg)
}

func (p *Parser) ErrorExpected(pos source.Pos, msg string) {
	msg = "expected " + msg
	if pos == p.Token.Pos {
		// error happened at the current position: provide more specific
		switch {
		case p.Token.Token == token.Semicolon && p.Token.Literal == "\n":
			msg += ", found newline"
		case p.Token.Token.IsLiteral():
			msg += ", found " + p.Token.Literal
		default:
			msg += ", found '" + p.Token.Token.String() + "'"
		}
	}
	p.Error(pos, msg)
}

func (p *Parser) ErrorExpectToken(got PToken, expected ...token.Token) (tok PToken) {
	names := make([]string, len(expected))
	for i, t := range expected {
		names[i] = fmt.Sprintf("'%s'", t.String())
	}

	msg := "expected " + strings.Join(names, " | ") + ", found "
	switch {
	case got.Token == token.Semicolon && got.Literal == "\n":
		msg += "newline"
	case got.Token.IsLiteral():
		msg += got.Literal
	default:
		msg += "'" + got.Token.String() + "'"
	}

	p.Error(got.Pos, msg)
	p.Next()
	return
}

func (p *Parser) ErrorExpectedExpr(expected, got node.Expr) {
	p.Error(got.Pos(), fmt.Sprintf("expected %T, but got %s (%[2]T)", expected, got))
}

func (p *Parser) consumeComment() (comment *ast.Comment, endline int) {
	// /*-style comments may end on a different line than where they start.
	// Scan the comment for '\n' chars and adjust endline accordingly.
	endline = source.MustFileLine(p.File, p.Token.Pos)
	if p.Token.Literal[1] == '*' {
		// don't use range here - no need to decode Unicode code points
		for i := 0; i < len(p.Token.Literal); i++ {
			if p.Token.Literal[i] == '\n' {
				endline++
			}
		}
	}

	comment = &ast.Comment{Slash: p.Token.Pos, Text: p.Token.Literal}
	p.next0()
	return
}

func (p *Parser) consumeCommentGroup(n int) (comments *ast.CommentGroup) {
	var list []*ast.Comment
	endline := source.MustFileLine(p.File, p.Token.Pos)
	for p.Token.Token == token.Comment && source.MustFileLine(p.File, p.Token.Pos) <= endline+n {
		var comment *ast.Comment
		comment, endline = p.consumeComment()
		list = append(list, comment)
		// A fenced block doc (`/**…**/`, `/***…***/`) is self-delimiting: end the
		// group here so an immediately following comment (e.g. a `///` lead doc on
		// the next line) is not absorbed into it.
		if strings.HasPrefix(comment.Text, "/**") {
			break
		}
	}

	comments = &ast.CommentGroup{List: list}
	p.comments = append(p.comments, comments)
	return
}

func (p *Parser) scan() (t PToken) {
	if p.ScanFunc != nil {
		return p.ScanFunc()
	}
	return p.Scanner.Scan()
}

func (p *Parser) PeekC(count int) (t []PToken) {
	if l := len(p.tokenBuffer); l > 0 {
		if count <= l {
			return p.tokenBuffer[:count]
		}
		count -= l
	}

	for ; count > 0; count-- {
		p.tokenBuffer = append(p.tokenBuffer, p.scan())
	}

	return p.tokenBuffer
}

func (p *Parser) PeekCb(on func(t PToken) (more bool)) {
	for _, t := range p.tokenBuffer {
		if !on(t) {
			return
		}
	}

	for {
		t := p.scan()
		p.tokenBuffer = append(p.tokenBuffer, t)
		if !on(t) {
			return
		}
	}
}

func (p *Parser) Peek() PToken {
	t := p.PeekC(1)
	return t[0]
}

func (p *Parser) PeekNoSpace() (r PToken) {
	p.PeekCb(func(t PToken) bool {
		if t.IsSpace() {
			return true
		}
		r = t
		return false
	})
	return
}

// atComprehensionFor reports whether a comprehension `for` clause begins at the
// current position — either directly, or after a newline so the `for` may start
// on its own line (`[elem\n for x in it]`). `for` is a keyword and can never be
// an array/dict element, so a newline followed by `for` is unambiguous.
func (p *Parser) atComprehensionFor() bool {
	if p.Token.Token == token.For {
		return true
	}
	return p.Token.IsSpace() && p.PeekNoSpace().Token == token.For
}

func (p *Parser) next0() {
	if p.Trace && p.Token.Pos.IsValid() {
		s := p.Token.Token.String()
		switch {
		case p.Token.Token.IsLiteral():
			p.PrintTrace(s, p.Token.Literal)
		case p.Token.Token.IsOperator(), p.Token.Token.IsKeyword():
			p.PrintTrace(`"` + s + `"`)
		default:
			p.PrintTrace(s)
		}
	}

	for _, t := range p.tokenBuffer {
		p.tokenBuffer = p.tokenBuffer[1:]
		p.Token = t
		return
	}

	p.Token = p.scan()
}

func (p *Parser) Next() *Parser {
	prev := p.Token.Pos
	p.PrevToken = p.Token
	p.leadComment = nil
	p.lineComment = nil

next:
	p.next0()
	switch p.Token.Token {
	case token.MixedText:
		if p.Token.Literal == "" {
			goto next
		}
	case token.Comment:
		if source.MustFileLine(p.File, p.Token.Pos) == source.MustFileLine(p.File, prev) {
			// line comment of prev token
			grp := p.consumeCommentGroup(0)
			if isDocCommentGroup(grp) {
				p.lineComment = grp
			}
		}
		// consume successor comments, if any
		var lead *ast.CommentGroup
		for p.Token.Token == token.Comment {
			// lead comment of next token
			lead = p.consumeCommentGroup(1)
		}
		// only attach as a lead doc when the group sits on the line directly
		// above the upcoming token (a blank line detaches it, e.g. a standalone
		// ROOT_BLOCK separated from the next statement).
		if isDocCommentGroup(lead) &&
			source.MustFileLine(p.File, p.Token.Pos) == p.commentGroupEndLine(lead)+1 {
			p.leadComment = lead
		}
	}

	p.postScan(p)
	return p
}

// commentGroupEndLine returns the source line of the group's last character.
func (p *Parser) commentGroupEndLine(g *ast.CommentGroup) int {
	return source.MustFileLine(p.File, g.End()-1)
}

// isDocCommentGroup reports whether every comment in g is a doc comment:
// SINGLE `///`, BLOCK `/**` … `**/`, or ROOT_BLOCK `/***` … `***/`. Regular
// `//` and `/* */` comments are not docs.
func isDocCommentGroup(g *ast.CommentGroup) bool {
	if g == nil || len(g.List) == 0 {
		return false
	}
	for _, c := range g.List {
		if !isDocCommentText(c.Text) {
			return false
		}
	}
	return true
}

// isDocCommentText reports whether a comment's text is a doc comment marker.
func isDocCommentText(text string) bool {
	// `///` single (but not `////`, a normal comment), or a `/**`/`/***` block.
	if strings.HasPrefix(text, "///") {
		return !strings.HasPrefix(text, "////")
	}
	return strings.HasPrefix(text, "/**")
}

func (p *Parser) SkipSpace() {
	for p.Token.IsSpace() {
		p.Next()
	}
}

func (p *Parser) PrintTrace(a ...any) {
	const (
		dots = ". . . . . . . . . . . . . . . . . . . . . . . . . . . . . . . "
		n    = len(dots)
	)

	filePos := source.MustFilePosition(p.File, p.Token.Pos)
	_, _ = fmt.Fprintf(p.TraceOut, "%5d: %5d:%3d: ", p.Token.Pos, filePos.Line,
		filePos.Column)
	i := 2 * p.indent
	for i > n {
		_, _ = fmt.Fprint(p.TraceOut, dots)
		i -= n
	}
	_, _ = fmt.Fprint(p.TraceOut, dots[0:i])
	_, _ = fmt.Fprintln(p.TraceOut, a...)
}

func (p *Parser) safePos(pos source.Pos) source.Pos {
	fileBase := p.File.Base
	fileSize := p.File.Size

	if int(pos) < fileBase || int(pos) > fileBase+fileSize {
		return source.Pos(fileBase + fileSize)
	}
	return pos
}

func tracep(p *Parser, msg string) *Parser {
	p.PrintTrace(msg, "(")
	p.indent++
	return p
}

func untracep(p *Parser) {
	p.indent--
	p.PrintTrace(")")
}

type BlockEnd struct {
	Token token.Token
	Next  bool
}

type BlockWrap struct {
	Start token.Token
	Ends  []BlockEnd
}

func isPrimiteValue(tok token.Token) bool {
	switch tok {
	case token.Ident,
		token.Int,
		token.Uint,
		token.Float,
		token.Decimal,
		token.Char,
		token.String,
		token.RawString,
		token.RawHeredoc,
		token.Heredoc,
		token.CodeStr,
		token.Symbol,
		token.Regex,
		token.Nil,
		token.True,
		token.False,
		token.Yes,
		token.No:
		return true
	}
	return false
}
