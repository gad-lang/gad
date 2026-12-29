// Copyright (c) 2020-2023 Ozan Hacıbekiroğlu.
// Use of this source code is governed by a MIT License
// that can be found in the LICENSE file.

package gad

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"gopkg.in/yaml.v3"

	"github.com/gad-lang/gad/parser"
	"github.com/gad-lang/gad/parser/ast"
	"github.com/gad-lang/gad/parser/node"
	"github.com/gad-lang/gad/parser/source"
	"github.com/gad-lang/gad/token"
)

func (c *Compiler) compileMultiParenExpr(nd *node.MultiParenExpr) error {
	args, err := nd.ToCallArgs(false)
	if err != nil {
		return c.error(err.Node, err)
	}
	return c.compileCallExpr(&node.CallExpr{
		Func:     node.EIdent(TMixedParams.Name(), nd.LParen.Pos),
		CallArgs: *args,
	})
}

func (c *Compiler) compileIfStmt(nd *node.IfStmt) error {
	// open new symbol table for the statement
	c.symbolTable = c.symbolTable.Fork(true)
	defer func() {
		c.symbolTable = c.symbolTable.Parent(false)
	}()

	if nd.Init != nil {
		if err := c.Compile(nd.Init); err != nil {
			return err
		}
	}

	jumpPos1 := -1
	var skipElse bool
	if v, ok := nd.Cond.(node.BoolExpr); !ok {
		// `x == nil` / `x != nil` compile as any condition (OpIsNil /
		// OpNotIsNil, then OpJumpFalsy, which pops it): OpJumpNotNil and
		// OpJumpNil are `??`'s, and leave the value on the stack on one of
		// their ways — a value too many after the if, and in a loop one more
		// each turn.
		if err := c.Compile(nd.Cond); err != nil {
			return err
		}

		// first jump placeholder
		jumpPos1 = c.emit(nd, OpJumpFalsy, 0)
		if err := c.Compile(nd.Body); err != nil {
			return err
		}
	} else if v.Bool() {
		if err := c.Compile(nd.Body); err != nil {
			return err
		}
		skipElse = true
	} else {
		jumpPos1 = c.emit(nd, OpJump, 0)
	}

	if !skipElse && nd.Else != nil {
		// second jump placeholder
		jumpPos2 := c.emit(nd, OpJump, 0)
		if jumpPos1 > -1 {
			// update first jump offset
			curPos := len(c.instructions)
			c.changeOperand(jumpPos1, curPos)
		}

		if err := c.Compile(nd.Else); err != nil {
			return err
		}
		// update second jump offset
		curPos := len(c.instructions)
		c.changeOperand(jumpPos2, curPos)
	} else {
		if jumpPos1 > -1 {
			// update first jump offset
			curPos := len(c.instructions)
			c.changeOperand(jumpPos1, curPos)
		}
	}
	return nil
}

func (c *Compiler) compileTryStmt(nd *node.TryStmt) error {
	/*
		// create a single symbol table for try-catch-finally
		// any `return` statement in finally block ignores already thrown error.
		try {
			// emit: OpSetupTry (CatchPos, FinallyPos)

			// emit: OpJump (FinallyPos) // jump to finally block to skip catch block.
		} catch err {
			// emit: OpSetupCatch
			//
			// catch block is optional.
			// if err is elided  in `catch {}`, OpPop removes the error from stack.
			// catch pops the error from error handler, re-throw requires explicit
			// throw expression `throw err`.
		} finally {
			// emit: OpSetupFinally
			//
			// finally block is optional if catch block is defined but
			// instructions are always generated for finally block even if not explicitly defined
			// to cleanup symbols and re-throw error if not handled in catch block.
			//
			// emit: OpThrow 0 // this is implicit re-throw operation without putting stack trace
		}
	*/
	// fork new symbol table for the statement
	c.symbolTable = c.symbolTable.Fork(true)
	c.tryCatchIndex++
	defer func() {
		c.symbolTable = c.symbolTable.Parent(false)
		c.emit(nd, OpThrow, 0) // implicit re-throw
	}()

	optry := c.emit(nd, OpSetupTry, 0, 0)
	var catchPos, finallyPos int
	if nd.Body != nil && len(nd.Body.Stmts) > 0 {
		// in order not to fork symbol table in Body, compile stmts here instead of in *BlockStmt
		for _, stmt := range nd.Body.Stmts {
			if err := c.Compile(stmt); err != nil {
				return err
			}
		}
	}

	var opjump int
	if nd.Catch != nil {
		// if there is no thrown error before catch statement, set catch ident to nil
		// otherwise jumping to finally and accessing ident in finally access previous set same index variable.
		if nd.Catch.Ident != nil {
			c.emit(nd.Catch, OpNil)
			symbol, exists := c.symbolTable.DefineLocal(nd.Catch.Ident.Name)
			if exists {
				c.emit(nd, OpSetLocal, symbol.Index)
			} else {
				c.emit(nd, OpDefineLocal, symbol.Index)
			}
		}

		opjump = c.emit(nd, OpJump, 0)
		catchPos = len(c.instructions)
		if err := c.Compile(nd.Catch); err != nil {
			return err
		}
	}

	c.tryCatchIndex--
	// always emit OpSetupFinally to cleanup
	if nd.Finally != nil {
		finallyPos = c.emit(nd.Finally, OpSetupFinally)
		if err := c.Compile(nd.Finally); err != nil {
			return err
		}
	} else {
		finallyPos = c.emit(nd, OpSetupFinally)
	}

	c.changeOperand(optry, catchPos, finallyPos)
	if nd.Catch != nil {
		// no need jumping if catch is not defined
		c.changeOperand(opjump, finallyPos)
	}
	return nil
}

// compileMatchExprAs compiles a PHP8-like match. The subject is evaluated once
// into a temp local and compared (strict equality) against each arm's
// conditions; an arm matches when the subject equals any of its conditions
// (`A, B: …`), and the first matching arm wins.
//
// Every arm yields exactly one value, and arms of the two forms may be mixed:
//   - `conds: result` leaves `result`.
//   - `conds { body }` runs the block; a `return <expr>` inside it yields the
//     match's value (asExpr only — see compileReturn), otherwise the block falls
//     through to `nil`.
//
// An optional `else` arm is the default; when nothing matches and there is no
// `else`, the match yields `nil`. asExpr is true when the match's value is used
// (assignment, argument, …) and false when it is a bare statement: only the
// former makes a block arm's `return` yield the match (the latter keeps `return`
// as a normal function return).
func (c *Compiler) compileMatchExprAs(nd *node.MatchExpr, asExpr bool) error {
	// locate the else arm (at most one)
	var elseArm *node.MatchArm
	for _, arm := range nd.Arms {
		if arm.IsElse() {
			if elseArm != nil {
				return c.Errorf(nd, "multiple else arms in match")
			}
			elseArm = arm
		}
	}

	c.symbolTable = c.symbolTable.Fork(true)
	defer func() { c.symbolTable = c.symbolTable.Parent(false) }()

	// evaluate the subject once into a temp local. A subject-less `match { … }`
	// (nd.Expr == nil) defaults the subject to `true`, so each arm's conditions
	// act as a multi-branch conditional.
	if nd.Expr != nil {
		if err := c.Compile(nd.Expr); err != nil {
			return err
		}
	} else {
		c.emit(nd, OpTrue)
	}
	subjectSym, _ := c.symbolTable.DefineLocal(":match")
	c.emit(nd, OpDefineLocal, subjectSym.Index)

	// In expression context, a block arm's `return` yields the match value: push
	// a match-return context so compileReturn routes those returns to the end.
	var mctx *matchExprCtx
	if asExpr {
		mctx = c.enterMatchExpr()
		defer c.leaveMatchExpr()
	}

	var endJumps []int
	for _, arm := range nd.Arms {
		if arm.IsElse() {
			continue // else handled after the loop
		}

		// `subject == cond_0 || subject == cond_1 || ...` — jump to the body on
		// the first matching condition, otherwise fall through to the next arm.
		var matchJumps []int
		for _, cond := range arm.Conds {
			c.emit(cond, OpGetLocal, subjectSym.Index)
			if err := c.Compile(cond); err != nil {
				return err
			}
			c.emit(cond, OpEqual)
			noMatch := c.emit(cond, OpJumpFalsy, 0)
			matchJumps = append(matchJumps, c.emit(cond, OpJump, 0))
			c.changeOperand(noMatch, len(c.instructions))
		}
		toNext := c.emit(nd, OpJump, 0)

		// body
		bodyStart := len(c.instructions)
		for _, j := range matchJumps {
			c.changeOperand(j, bodyStart)
		}
		if err := c.compileMatchArmBody(arm); err != nil {
			return err
		}
		endJumps = append(endJumps, c.emit(nd, OpJump, 0))

		c.changeOperand(toNext, len(c.instructions))
	}

	// no condition matched: run the else arm, or yield nil.
	if elseArm != nil {
		if err := c.compileMatchArmBody(elseArm); err != nil {
			return err
		}
	} else {
		c.emit(nd, OpNil)
	}

	end := len(c.instructions)
	for _, j := range endJumps {
		c.changeOperand(j, end)
	}
	if mctx != nil {
		// block-arm `return <expr>` jumps land here with the value on the stack.
		for _, j := range mctx.yields {
			c.changeOperand(j, end)
		}
	}
	return nil
}

// compileMatchArmBody compiles a single match arm body, leaving exactly one value
// on the stack: a `conds: result` arm leaves `result`; a `conds { body }` arm
// runs the block and falls through to nil (a `return` inside may have yielded a
// value earlier and jumped past this nil — see compileReturn).
func (c *Compiler) compileMatchArmBody(arm *node.MatchArm) error {
	if arm.Body != nil {
		if err := c.Compile(arm.Body); err != nil {
			return err
		}
		c.emit(arm.Body, OpNil)
		return nil
	}
	return c.Compile(arm.Result)
}

// wrapComprehensionClauses wraps an innermost statement with the comprehension's
// `for`/`if` clauses (outermost clause first), producing nested ForInStmt/IfStmt.
func wrapComprehensionClauses(clauses []*node.ComprehensionClause, inner node.Stmt) node.Stmt {
	body := inner
	for i := len(clauses) - 1; i >= 0; i-- {
		cl := clauses[i]
		block := &node.BlockStmt{Stmts: node.Stmts{body}}
		if cl.For {
			key := cl.Key
			if key == nil {
				key = node.EEmptyIdent(cl.Value.Pos())
			}
			body = &node.ForInStmt{
				Key:      key,
				Value:    cl.Value,
				Iterable: cl.Iterable,
				Body:     block,
			}
		} else {
			body = &node.IfStmt{Cond: cl.Cond, Body: block}
		}
	}
	return body
}

// compileArrayComprehension compiles `[elem for x in it if cond ...]` by
// building a temp array and appending elem for each iteration that passes the
// filters, then leaving the array on the stack.
func (c *Compiler) compileArrayComprehension(nd *node.ArrayComprehension) error {
	c.symbolTable = c.symbolTable.Fork(true)
	defer func() { c.symbolTable = c.symbolTable.Parent(false) }()

	// :compr := []
	resultSym, _ := c.symbolTable.DefineLocal(":compr")
	c.emit(nd, OpArray, 0)
	c.emit(nd, OpDefineLocal, resultSym.Index)

	result := &node.IdentExpr{Name: ":compr"}
	// :compr += elem  (the `+=` operator appends a single element to the array)
	inner := &node.AssignStmt{
		LHS:   []node.Expr{result},
		RHS:   []node.Expr{nd.Element},
		Token: token.AddAssign,
	}

	if err := c.Compile(wrapComprehensionClauses(nd.Clauses, inner)); err != nil {
		return err
	}

	c.emit(nd, OpGetLocal, resultSym.Index)
	return nil
}

// compileDictComprehension compiles
// `{k1: v1, [ke]: ve, ... for x in it if cond}` by building a dict bound to the
// special variable `_` and, for each passing iteration, assigning every element
// into it. Static keys (`name:`) use the literal name; computed keys (`[expr]:`)
// evaluate the expression. Value expressions may read/modify the in-progress
// dict via `_` (e.g. `_.z ?? 20`).
func (c *Compiler) compileDictComprehension(nd *node.DictComprehension) error {
	c.symbolTable = c.symbolTable.Fork(true)
	defer func() { c.symbolTable = c.symbolTable.Parent(false) }()

	// `_` refers to the dict being built
	resultSym, _ := c.symbolTable.DefineLocal("_")
	c.emit(nd, OpDict, 0)
	c.emit(nd, OpDefineLocal, resultSym.Index)

	// inner body: _[k1] = v1; _[k2] = v2; ...
	var stmts node.Stmts
	for _, el := range nd.Elements {
		stmts = append(stmts, &node.AssignStmt{
			LHS: []node.Expr{&node.IndexExpr{
				X:     &node.IdentExpr{Name: "_"},
				Index: el.BuildKeyExpr(),
			}},
			RHS:   []node.Expr{el.Value},
			Token: token.Assign,
		})
	}
	inner := &node.BlockStmt{Stmts: stmts}

	if err := c.Compile(wrapComprehensionClauses(nd.Clauses, inner)); err != nil {
		return err
	}

	c.emit(nd, OpGetLocal, resultSym.Index)
	return nil
}

// compileOrExpr compiles an `expr or fallback` error-fallback expression. It is
// desugared to a try/catch that evaluates Expr and, on a thrown error, evaluates
// Fallback instead with the caught error bound to the local `$err`. The result
// (either value) is left on the stack.
func (c *Compiler) compileOrExpr(nd *node.OrExpr) error {
	// fork a new symbol table so `$err` and the temp result do not leak
	c.symbolTable = c.symbolTable.Fork(true)
	c.tryCatchIndex++

	// temp local holding the resulting value of the whole expression
	tmp, _ := c.symbolTable.DefineLocal(":or")
	c.emit(nd, OpNil)
	c.emit(nd, OpDefineLocal, tmp.Index)

	optry := c.emit(nd, OpSetupTry, 0, 0)

	// try body: evaluate Expr and store its value
	if err := c.Compile(nd.Expr); err != nil {
		return err
	}
	c.emit(nd, OpSetLocal, tmp.Index)
	opjump := c.emit(nd, OpJump, 0)

	// catch body: bind $err and evaluate Fallback
	catchPos := len(c.instructions)
	c.emit(nd, OpSetupCatch)
	errSym, exists := c.symbolTable.DefineLocal("$err")
	if exists {
		c.emit(nd, OpSetLocal, errSym.Index)
	} else {
		c.emit(nd, OpDefineLocal, errSym.Index)
	}
	if err := c.Compile(nd.Fallback); err != nil {
		return err
	}
	c.emit(nd, OpSetLocal, tmp.Index)
	// If the fallback itself evaluated to an error, re-throw it (so
	// `x() or error("...")` propagates the new error); otherwise it is the
	// resulting value (so `x() or 2` / `x() or ("..." + $err)` yield a value).
	c.emit(nd, OpGetBuiltin, int(BuiltinIsError))
	c.emit(nd, OpGetLocal, tmp.Index)
	c.emit(nd, OpCall, 1, 0)
	opNotErr := c.emit(nd, OpJumpFalsy, 0)
	c.emit(nd, OpGetLocal, tmp.Index)
	c.emit(nd, OpThrow, 1)

	c.tryCatchIndex--

	// finally: cleanup + implicit re-throw (no-op when catch handled the error)
	finallyPos := c.emit(nd, OpSetupFinally)
	c.emit(nd, OpThrow, 0)

	c.changeOperand(optry, catchPos, finallyPos)
	c.changeOperand(opjump, finallyPos)
	c.changeOperand(opNotErr, finallyPos)

	c.symbolTable = c.symbolTable.Parent(false)

	// push the resulting value
	c.emit(nd, OpGetLocal, tmp.Index)
	return nil
}

func (c *Compiler) compileCatchStmt(nd *node.CatchStmt) error {
	c.emit(nd, OpSetupCatch)
	if nd.Ident != nil {
		symbol, exists := c.symbolTable.DefineLocal(nd.Ident.Name)
		if exists {
			c.emit(nd, OpSetLocal, symbol.Index)
		} else {
			c.emit(nd, OpDefineLocal, symbol.Index)
		}
	} else {
		c.emit(nd, OpPop)
	}

	if nd.Body == nil {
		return nil
	}

	// in order not to fork symbol table in Body, compile stmts here instead of in *BlockStmt
	for _, stmt := range nd.Body.Stmts {
		if err := c.Compile(stmt); err != nil {
			return err
		}
	}
	return nil
}

func (c *Compiler) compileFinallyStmt(nd *node.FinallyStmt) error {
	if nd.Body == nil {
		return nil
	}

	// in order not to fork symbol table in Body, compile stmts here instead of in *BlockStmt
	for _, stmt := range nd.Body.Stmts {
		if err := c.Compile(stmt); err != nil {
			return err
		}
	}
	return nil
}

func (c *Compiler) compileThrowStmt(nd *node.ThrowStmt) error {
	if nd.Expr != nil {
		if err := c.Compile(nd.Expr); err != nil {
			return err
		}
	}
	c.emit(nd, OpThrow, 1)
	return nil
}

func (c *Compiler) compileThrowExpr(nd *node.ThrowExpr) error {
	if nd.Expr != nil {
		if err := c.Compile(nd.Expr); err != nil {
			return err
		}
	}
	c.emit(nd, OpThrow, 1)
	return nil
}

func (c *Compiler) compileDeclStmt(nd *node.DeclStmt) error {
	decl := nd.Decl.(*node.GenDecl)
	if len(decl.Specs) == 0 {
		return c.Errorf(nd, "empty declaration not allowed")
	}

	switch decl.Tok {
	case token.Param:
		return c.compileDeclParam(decl)
	case token.Global:
		return c.compileDeclGlobal(decl)
	case token.Var, token.Const:
		return c.compileDeclValue(decl)
	}
	return nil
}

func (c *Compiler) compileDeclParam(nd *node.GenDecl) error {
	if c.symbolTable.parent != nil {
		return c.Errorf(nd, "param not allowed in this scope")
	}

	var (
		positionalSpecs, namedSpecs = nd.Params()
		positional                  = make([]*Param, len(positionalSpecs))
		named                       = make([]*NamedParam, len(namedSpecs))
	)

	for i, spec := range positionalSpecs {
		var (
			p = &Param{
				Name: spec.Ident.Ident.Name,
				Var:  spec.Var,
			}
		)

		symbol, err := c.requireSymbol(nd, p.Name)
		if err != nil {
			return err
		}

		p.Symbol = &symbol.SymbolInfo

		// Resolved the way every other declared type is (typeExprSymbols), so a
		// param's type may be structural too — `param xs []int` — and not only
		// a name.
		symbols := make([]*SymbolInfo, 0, len(spec.Ident.Type))
		for _, t := range spec.Ident.Type {
			syms, err := c.typeExprSymbols(t)
			if err != nil {
				return err
			}
			symbols = append(symbols, syms...)
		}
		p.TypesSymbols = symbols

		if spec.Var {
			if i != len(positionalSpecs)-1 {
				return c.Errorf(nd,
					"only last param accept variadic")
			}
			c.variadic = true
		}

		positional[i] = p
	}

	var namedSpecCount = len(namedSpecs)

	for i, spec := range namedSpecs {
		np := &NamedParam{
			Name:         spec.Ident.Ident.Name,
			Var:          spec.Var,
			TypesSymbols: make(ParamType, 0),
		}

		symbol, err := c.requireSymbol(nd, np.Name)
		if err != nil {
			return err
		}
		np.Symbol = &symbol.SymbolInfo

		if spec.Var {
			if i != len(namedSpecs)-1 {
				return c.Errorf(nd,
					"only last named param accept variadic")
			}

			namedSpecCount--
			c.varNamedParams = true
		} else {
			if spec.Value == nil {
				spec.Value = node.Flag(false, spec.Pos())
			}
			np.Value = spec.Value.String()
			np.TypesSymbols = make(ParamType, 0, len(spec.Ident.Type))
			for _, t := range spec.Ident.Type {
				syms, err := c.typeExprSymbols(t)
				if err != nil {
					return err
				}
				np.TypesSymbols = append(np.TypesSymbols, syms...)
			}
		}

		named[i] = np
	}

	if err := c.symbolTable.defineParams(NewParams(positional...), NewNamedParams(named...)); err != nil {
		return c.error(nd, err)
	}

	stmts := c.helperBuildKwargsStmts(namedSpecCount, func(index int) (name *node.IdentExpr, value node.Expr) {
		spec := namedSpecs[index]
		return spec.Ident.Ident, spec.Value
	})

	return c.Compile(&node.BlockStmt{Stmts: stmts})
}

func (c *Compiler) compileDeclGlobal(nd *node.GenDecl) error {
	// the scopes examples opened are of the module (compileExample)
	st := c.symbolTable
	for st.example && st.parent != nil {
		st = st.parent
	}
	if st.parent != nil {
		return c.Errorf(nd, "global not allowed in this scope")
	}

	for _, sp := range nd.Specs {
		var (
			ident   *node.IdentExpr
			value   node.Expr
			absent  bool
			typedID *node.TypedIdentExpr
		)
		switch spec := sp.(type) {
		case *node.ParamSpec:
			typedID = spec.Ident
		case *node.NamedParamSpec:
			typedID = spec.Ident
			value = spec.Value
			absent = spec.AbsentDefault
		default:
			return c.Errorf(nd, "invalid global declaration spec %T", sp)
		}
		ident = typedID.Ident

		symbol, err := c.symbolTable.DefineGlobal(ident.Name)
		if err != nil {
			return c.error(nd, err)
		}
		symbol.Index = c.addConstant(Str(ident.Name))

		if value == nil {
			continue
		}
		// Emit the default. `= v` applies when the global is nil or absent
		// (`name ??= v`); `!?= v` applies only when it is absent, tested against
		// the live globals object (`@g[name] !?= v`).
		pos := ident.Pos()
		var stmt node.Stmt
		if absent {
			target := node.EIndex(
				&node.GlobalsLit{TokenPos: pos},
				node.Str(ident.Name, pos), pos, pos)
			stmt = node.SAssign([]node.Expr{target}, []node.Expr{value}, token.AbsentAssign, pos)
		} else {
			stmt = node.SAssign([]node.Expr{ident}, []node.Expr{value}, token.NullichAssign, pos)
		}
		if err := c.Compile(stmt); err != nil {
			return err
		}
	}
	return nil
}

func (c *Compiler) compileDeclValue(nd *node.GenDecl) error {
	var (
		isConst  bool
		lastExpr node.Expr
	)
	if nd.Tok == token.Const {
		isConst = true
		defer func() { c.iotaVal = -1 }()
	}

	for _, sp := range nd.Specs {
		spec := sp.(*node.ValueSpec)
		if isConst {
			if spec.Data != nil {
				if v, ok := spec.Data.(int); ok {
					c.iotaVal = v
				} else {
					return c.Errorf(nd, "invalid iota value")
				}
			}
		}

		// Destructuring declaration: route the pattern through the assignment
		// compiler with the const/var keyword (`const { … } = v`, `[ … ] = v`).
		if spec.Pattern != nil {
			var v node.Expr = &node.NilLit{}
			if len(spec.Values) > 0 && spec.Values[0] != nil {
				v = spec.Values[0]
			}
			assign := &node.AssignStmt{Token: token.Define, LHS: []node.Expr{spec.Pattern}, RHS: []node.Expr{v}}
			if err := c.atDo(assign, func() error {
				return c.compileAssignStmt(assign, assign.LHS, assign.RHS, nd.Tok, assign.Token)
			}); err != nil {
				return err
			}
			continue
		}

		for i, ident := range spec.Idents {
			leftExpr := []node.Expr{ident}
			var v node.Expr
			if i < len(spec.Values) {
				v = spec.Values[i]
			}

			if v == nil {
				if isConst && lastExpr != nil {
					v = lastExpr
				} else {
					v = &node.NilLit{TokenPos: ident.Pos()}
				}
			} else {
				lastExpr = v
			}

			typed := spec.TypedAt(i)
			if typed != nil {
				// of its type: what it is given made a value of it
				v = typedValueExpr(v, typed)
			}

			assign := &node.AssignStmt{
				Token:    token.Define,
				LHS:      leftExpr,
				RHS:      []node.Expr{v},
				TokenPos: ident.Pos(),
			}

			if err := c.atDo(assign, func() error {
				return c.compileAssignStmt(assign, assign.LHS, assign.RHS, nd.Tok, assign.Token)
			}); err != nil {
				return err
			}
			if typed != nil {
				if sym, ok := c.symbolTable.Resolve(ident.Name); ok {
					sym.Typed = typed
				}
			}
		}
	}
	return nil
}

func (c *Compiler) checkAssignment(
	nd ast.Node,
	lhs []node.Expr,
	rhs []node.Expr,
	op token.Token,
) (bool, error) {
	numLHS, numRHS := len(lhs), len(rhs)
	if numRHS > 1 {
		// Parallel multi-value assignment `a, b = 1, 2` needs several targets and
		// a plain `=`/`:=`; the several right-side expressions are gathered into an
		// array and destructured (see compileAssignStmt). Any other shape (a single
		// target, or a compound operator like `+=`) has no meaning.
		if numLHS <= 1 || (op != token.Assign && op != token.Define) {
			return false, c.Errorf(nd,
				"multiple expressions on the right side not supported")
		}
	}

	var selector bool
Loop:
	for _, expr := range lhs {
		switch expr.(type) {
		case *node.SelectorExpr, *node.IndexExpr:
			selector = true
			break Loop
		}
	}

	if selector {
		if op == token.Define {
			// using selector on new variable does not make sense
			return false, c.Errorf(nd, "operator ':=' not allowed with selector")
		}
	}

	return true, nil
}

func (c *Compiler) compileAssignStmt(
	nd ast.Node,
	lhs []node.Expr,
	rhs []node.Expr,
	keyword token.Token,
	op token.Token,
) error {
	compile, err := c.checkAssignment(nd, lhs, rhs, op)
	if err != nil || !compile {
		return err
	}

	// a var declared with a type takes values of it: `x = v` is
	// `x = :typedValue(v, T)`, `x += v` is `x = :typedValue(x + v, T)`
	if keyword == token.Var && len(lhs) == 1 && len(rhs) == 1 && op != token.Define {
		if id, ok := lhs[0].(*node.IdentExpr); ok {
			if sym, ok := c.symbolTable.Resolve(id.Name); ok {
				if typed := sym.TypedOf(); typed != nil {
					v := rhs[0]
					if op != token.Assign {
						bin := token.Unassign(op)
						if bin == op || bin == token.Inc || bin == token.Dec {
							return c.Errorf(nd, "%s of the typed %s: write %s = …", op, id.Name, id.Name)
						}
						v = &node.BinaryExpr{Token: bin, LHS: id, RHS: v, TokenPos: v.Pos()}
					}
					rhs = []node.Expr{typedValueExpr(v, typed)}
					op = token.Assign
				}
			}
		}
	}

	// Parallel multi-value assignment: `a, b = 1, 2` (and with a trailing
	// `*rest`, `a, b, *rest = 1, 2, 3, 4`). Gather the several right-side
	// expressions into a single array literal — spreads inside it still flatten —
	// and reuse the array-destructuring machinery below. checkAssignment has
	// already ensured there is more than one target and a plain `=`/`:=`.
	if len(rhs) > 1 {
		rhs = []node.Expr{&node.ArrayExpr{Elements: rhs}}
	}

	// A single destructuring pattern on the left: `{ … }` / `(; … )` (dict),
	// `( pos ; named )` (mixed) or `[ … ]` (bracketed array).
	var bracketDestruct bool
	if len(lhs) == 1 {
		switch pat := lhs[0].(type) {
		case *node.KeyValueArrayLit:
			return c.compileDictDestructuring(nd, pat, rhs, keyword, op)
		case *node.MultiParenExpr:
			return c.compileMixedParamsDestructuring(nd, pat, rhs, keyword, op)
		case *node.ArrayExpr:
			// `[a, b] = arr` — unwrap to element targets. Unlike `a, b = arr` it
			// destructures even with a single element.
			if op == token.Assign || op == token.Define {
				lhs = pat.Elements
				bracketDestruct = true
			}
		}
	}

	var isArrDestruct bool
	var tempArrSymbol *Symbol
	// +=, -=, *=, /=
	if op != token.Assign && op != token.Define {
		if err := c.Compile(lhs[0]); err != nil {
			return err
		}
	} else if len(lhs) > 1 || bracketDestruct {
		isArrDestruct = true
		// A `*rest` target is only valid as the last element.
		for i, expr := range lhs {
			if _, ok := expr.(*node.ArgVarLit); ok && i != len(lhs)-1 {
				return c.Errorf(nd, "rest element must be last in destructuring")
			}
		}
		// ignore redefinition of :array symbol, it can be used multiple times
		// within a block.
		tempArrSymbol, _ = c.symbolTable.DefineLocal(":array")
		// ignore disabled builtins of symbol table for BuiltinMakeArray because
		// it is required to handle destructuring assignment.
		if _, ok := lhs[len(lhs)-1].(*node.ArgVarLit); ok {
			// A trailing `*rest` collects the remaining elements: :makeArrayRest
			// returns the leading fixed targets (padded) plus the rest as the last
			// element, so the destructuring loop indexes both uniformly.
			c.emit(nd, OpGetBuiltin, int(BuiltinMakeArrayRest))
			c.emit(nd, OpConstant, c.addConstant(Int(len(lhs)-1)))
		} else {
			c.emit(nd, OpGetBuiltin, int(BuiltinMakeArray))
			c.emit(nd, OpConstant, c.addConstant(Int(len(lhs))))
		}
	}

	if op == token.AddAssign {
		switch lhs[0].(type) {
		case *node.ModuleLit:
			// compile RHSs
			for _, expr := range rhs {
				if err := c.Compile(expr); err != nil {
					return err
				}
			}
			c.emit(nd, OpSelfAssign, int(token.Unassign(op)))
			return nil
		}
	}

	if op == token.Assign {
		switch lhs[0].(type) {
		case *node.StdInLit, *node.StdOutLit, *node.StdErrLit:
			var fd int64
			switch lhs[0].(type) {
			case *node.StdOutLit:
				fd = 1
			case *node.StdErrLit:
				fd = 2
			}
			return c.compileCallExpr(&node.CallExpr{
				Func: &node.IdentExpr{Name: BuiltinStdIO.String()},
				CallArgs: node.CallArgs{Args: node.CallExprPositionalArgs{Values: []node.Expr{
					&node.IntLit{Value: fd},
					rhs[0],
				}}},
			})
		}
	}

	if op == token.NullichAssign || op == token.LOrAssign || op == token.NoCoalesceAssign {
		op2 := OpJumpNotNil
		switch op {
		case token.LOrAssign:
			op2 = OpOrJump
		case token.NoCoalesceAssign:
			op2 = OpJumpNotNo
		}
		jumpPos := c.emit(nd, op2, 0)
		// compile RHSs
		for _, expr := range rhs {
			if err := c.Compile(expr); err != nil {
				return err
			}
		}
		if err := c.compileDefineAssign(nd, lhs[0], keyword, token.Assign, false); err != nil {
			return err
		}
		c.changeOperand(jumpPos, len(c.instructions))
		return nil
	}

	// Fast path for the spread self-assign `target ++= a, b, c` (or the array
	// literal `target ++= [a, b, c]`): the target is already on the stack. Emit
	// the elements and hand them to OpSelfAssignN as a borrowed stack view rather
	// than building an intermediate Array (OpArray) that the `++=` handler would
	// only copy out anyway. Restricted to a spread-free array so the element
	// count is static (a `*rest` element uses concatenation, not a plain
	// OpArray). See doc/operators.md.
	if !isArrDestruct && op == token.IncAssign && len(rhs) == 1 {
		if arr, ok := rhs[0].(*node.ArrayExpr); ok && !arrayHasSpread(arr) {
			for _, el := range arr.Elements {
				if err := c.Compile(el); err != nil {
					return err
				}
			}
			c.emit(nd, OpSelfAssignN, int(token.Inc), len(arr.Elements))
			return c.compileDefineAssign(nd, lhs[0], keyword, op, false)
		}
	}

	// compile RHSs
	for _, expr := range rhs {
		if err := c.Compile(expr); err != nil {
			return err
		}
	}

	if isArrDestruct {
		return c.compileDestructuring(nd, lhs, tempArrSymbol, keyword, op)
	}

	if op > token.GroupSelfAssignOperatorBegin && op < token.GroupSelfAssignOperatorEnd {
		c.emit(nd, OpSelfAssign, int(token.Unassign(op)))
	}

	return c.compileDefineAssign(nd, lhs[0], keyword, op, false)
}

// arrayHasSpread reports whether an array literal has a `*x` spread element.
func arrayHasSpread(nd *node.ArrayExpr) bool {
	for _, el := range nd.Elements {
		if _, ok := el.(*node.ArgVarLit); ok {
			return true
		}
	}
	return false
}

func (c *Compiler) compileDestructuring(
	nd ast.Node,
	lhs []node.Expr,
	tempArrSymbol *Symbol,
	keyword token.Token,
	op token.Token,
) error {
	c.emit(nd, OpCall, 2, 0)
	c.emit(nd, OpDefineLocal, tempArrSymbol.Index)
	numLHS := len(lhs)
	var found int

	for lhsIndex, expr := range lhs {
		// A trailing `*rest` target: :makeArrayRest already placed the remaining
		// elements at this index, so assign the inner variable directly.
		if av, ok := expr.(*node.ArgVarLit); ok {
			expr = av.Value
		}
		if op == token.Define {
			if term, ok := expr.(*node.IdentExpr); ok {
				if _, ok = c.symbolTable.find(term.Name); ok {
					found++
				}
			}
			if found == numLHS {
				return c.Errorf(nd, "no new variable on left side")
			}
		}

		c.emit(nd, OpGetLocal, tempArrSymbol.Index)
		c.emit(nd, OpConstant, c.addConstant(Int(lhsIndex)))
		c.emit(nd, OpGetIndex, 1)
		err := c.compileDefineAssign(nd, expr, keyword, op, keyword != token.Const)
		if err != nil {
			return err
		}
	}

	if !c.symbolTable.InBlock() {
		// blocks set nil to variables defined in it after block
		c.emit(nd, OpNil)
		c.emit(nd, OpSetLocal, tempArrSymbol.Index)
	}
	return nil
}

// destructureKeyName extracts the identifier or string-literal name used as a
// dict key / target variable in a dict-destructuring element.
func destructureKeyName(e node.Expr) (string, bool) {
	switch t := e.(type) {
	case *node.IdentExpr:
		return t.Name, true
	case *node.TypedIdentExpr:
		return t.Ident.Name, true
	case *node.StrLit:
		return t.Value(), true
	}
	return "", false
}

// compileDictDestructuring compiles `(;a, _b:b, r=2, **other) = dict`.
//
//	a        -> a    = dict["a"]            (nil when absent)
//	_b:b     -> _b   = dict["b"]            (rename)
//	r=2      -> r    = dict["r"] ?? 2       (fallback default)
//	**other  -> other = remaining keys      (optional, must be last)
func (c *Compiler) compileDictDestructuring(
	nd ast.Node,
	kva *node.KeyValueArrayLit,
	rhs []node.Expr,
	keyword token.Token,
	op token.Token,
) error {
	if op != token.Assign && op != token.Define {
		return c.Errorf(nd, "operator %q not allowed with dict destructuring",
			op.String())
	}

	var (
		pairs   []*node.KeyValuePairLit
		restVar node.Expr
	)
	for _, el := range kva.Elements {
		switch e := el.(type) {
		case *node.KeyValuePairLit:
			if restVar != nil {
				return c.Errorf(nd, "** rest target must be the last element")
			}
			pairs = append(pairs, e)
		case *node.NamedArgVarLit:
			if restVar != nil {
				return c.Errorf(nd, "only one ** rest target is allowed")
			}
			restVar = e.Value
		default:
			return c.Errorf(nd, "invalid dict destructuring target %T", el)
		}
	}

	// evaluate the source once, converting it to a dict via the default dict()
	// constructor so any ToDictConverter (dict, module, KeyValueArray, namedArgs,
	// …) can be destructured by key. dict(aDict) is the same dict, so the common
	// case is not copied here (the **rest path copies when it needs to).
	c.emit(nd, OpGetBuiltin, int(BuiltinDict))
	if err := c.Compile(rhs[0]); err != nil {
		return err
	}
	c.emit(nd, OpCall, 1, 0)
	dictSym, _ := c.symbolTable.DefineLocal(":dict")
	c.emit(nd, OpDefineLocal, dictSym.Index)

	hasRest := restVar != nil
	if hasRest {
		// copy so consumed keys can be removed for **other without mutating the
		// source dict
		c.emit(nd, OpGetBuiltin, int(BuiltinCopy))
		c.emit(nd, OpGetLocal, dictSym.Index)
		c.emit(nd, OpCall, 1, 0)
		c.emit(nd, OpSetLocal, dictSym.Index)
	}

	// `:=` defines new locals for all targets; `=` assigns to all targets
	// (which must already be defined).
	allowRedefine := keyword != token.Const
	for _, pair := range pairs {
		// Both the `(; … )` and `{ … }` forms are key-on-the-left: Key names the
		// source dict key, and `key: target` (Colon) binds it to the variable
		// Value; a bare key binds to a same-named variable.
		dictKey, ok := destructureKeyName(pair.Key)
		if !ok {
			return c.Errorf(nd, "invalid dict destructuring key %T", pair.Key)
		}
		target := pair.Key
		if pair.Colon {
			target = pair.Value // `key: target`
		}

		// push dict[dictKey]
		c.emit(nd, OpGetLocal, dictSym.Index)
		c.emit(nd, OpConstant, c.addConstant(Str(dictKey)))
		c.emit(nd, OpGetIndex, 1)

		// fallback default: `name=expr` uses expr when the key is absent (nil)
		if !pair.Colon && pair.Value != nil {
			jp := c.emit(nd, OpJumpNotNil, 0)
			if err := c.Compile(pair.Value); err != nil {
				return err
			}
			c.changeOperand(jp, len(c.instructions))
		}

		if err := c.compileDefineAssign(nd, target, keyword, op, allowRedefine); err != nil {
			return err
		}

		if hasRest {
			// remove the consumed key from the copy (dict + key -> OpDelete)
			c.emit(nd, OpGetLocal, dictSym.Index)
			c.emit(nd, OpConstant, c.addConstant(Str(dictKey)))
			c.emit(nd, OpDelete)
		}
	}

	if hasRest {
		c.emit(nd, OpGetLocal, dictSym.Index)
		if err := c.compileDefineAssign(nd, restVar, keyword, op, allowRedefine); err != nil {
			return err
		}
	}

	if !c.symbolTable.InBlock() {
		c.emit(nd, OpNil)
		c.emit(nd, OpSetLocal, dictSym.Index)
	}
	return nil
}

// compileMixedParamsDestructuring compiles
// `(a, b, **pos_rest; c, p:d, r=2, **named_rest) = mp` against a MixedParams
// value. The positional side reads mp.positional (with an optional `**rest`
// slice); the named side reuses dict destructuring against dict(mp.named).
func (c *Compiler) compileMixedParamsDestructuring(
	nd ast.Node,
	mp *node.MultiParenExpr,
	rhs []node.Expr,
	keyword token.Token,
	op token.Token,
) error {
	if op != token.Assign && op != token.Define {
		return c.Errorf(nd, "operator %q not allowed with destructuring", op.String())
	}

	// evaluate the source MixedParams once into a temp local
	if err := c.Compile(rhs[0]); err != nil {
		return err
	}
	mpSym, _ := c.symbolTable.DefineLocal("$__mp")
	c.emit(nd, OpDefineLocal, mpSym.Index)

	mpIdent := func() node.Expr { return &node.IdentExpr{Name: "$__mp"} }
	positional := func() node.Expr { return node.ESelector(mpIdent(), node.Str("positional", 0)) }

	allowRedefine := keyword != token.Const

	// positional targets: a = mp.positional[i]; *rest = mp.positional[i:]. The
	// positional rest uses a single `*` (like a variadic parameter `func(a,
	// *rest)`); `**rest` is accepted as a lenient alias.
	var restSeen bool
	for i, el := range mp.PositionalElements {
		var restVar node.Expr
		switch e := el.(type) {
		case *node.ArgVarLit: // *rest
			restVar = e.Value
		case *node.NamedArgVarLit: // **rest (lenient alias)
			restVar = e.Value
		}
		if restVar != nil {
			if restSeen {
				return c.Errorf(nd, "only one positional rest (*rest) target is allowed")
			}
			restSeen = true
			slice := node.ESlice(positional(), &node.IntLit{Value: int64(i)}, nil, 0, 0)
			if err := c.compileDefineAssignValue(nd, restVar, slice, keyword, op, allowRedefine); err != nil {
				return err
			}
			continue
		}
		if restSeen {
			return c.Errorf(nd, "positional rest (*rest) target must be last")
		}
		idx := node.EIndex(positional(), &node.IntLit{Value: int64(i)}, 0, 0)
		if err := c.compileDefineAssignValue(nd, el, idx, keyword, op, allowRedefine); err != nil {
			return err
		}
	}

	// named targets: reuse dict destructuring against dict(mp.named)
	if len(mp.NamedElements) > 0 {
		named := node.ESelector(mpIdent(), node.Str("named", 0))
		dictCall := &node.CallExpr{
			Func: &node.IdentExpr{Name: BuiltinDict.String()},
			CallArgs: node.CallArgs{Args: node.CallExprPositionalArgs{
				Values: []node.Expr{named},
			}},
		}
		kva := &node.KeyValueArrayLit{Elements: mp.NamedElements}
		if err := c.compileDictDestructuring(nd, kva, []node.Expr{dictCall}, keyword, op); err != nil {
			return err
		}
	}

	if !c.symbolTable.InBlock() {
		c.emit(nd, OpNil)
		c.emit(nd, OpSetLocal, mpSym.Index)
	}
	return nil
}

// compileDefineAssignValue compiles `target OP value`, where value is an
// expression that is evaluated and then bound to target.
func (c *Compiler) compileDefineAssignValue(
	nd ast.Node,
	target node.Expr,
	value node.Expr,
	keyword token.Token,
	op token.Token,
	allowRedefine bool,
) error {
	if err := c.Compile(value); err != nil {
		return err
	}
	return c.compileDefineAssign(nd, target, keyword, op, allowRedefine)
}

func (c *Compiler) compileDefine(
	nd ast.Node,
	ident string,
	allowRedefine bool,
	keyword token.Token,
) error {
	symbol, exists := c.symbolTable.DefineLocal(ident)
	if exists && symbol.hoistPending && keyword == token.Const {
		// a const the block declared at its start: assigned here
		symbol.hoistPending = false
		c.emit(nd, OpSetLocal, symbol.Index)
		return nil
	}
	if !allowRedefine && exists && ident != "_" {
		return c.Errorf(nd, "%q redeclared in this block", ident)
	}

	if symbol.Constant {
		return c.Errorf(nd, "assignment to constant variable %q", ident)
	}
	if c.iotaVal > -1 && ident == "iota" && keyword == token.Const {
		return c.Errorf(nd, "assignment to iota")
	}

	c.emit(nd, OpDefineLocal, symbol.Index)
	symbol.Assigned = true
	symbol.Constant = keyword == token.Const && ident != "_"
	return nil
}

func (c *Compiler) compileAssign(
	nd ast.Node,
	symbol *Symbol,
	ident string,
) error {
	if symbol.Constant {
		return c.Errorf(nd, "assignment to constant variable %q", ident)
	}

	switch symbol.Scope {
	case ScopeLocal:
		c.emit(nd, OpSetLocal, symbol.Index)
		symbol.Assigned = true
	case ScopeFree:
		c.emit(nd, OpSetFree, symbol.Index)
		symbol.Assigned = true
		s := symbol
		for s != nil {
			if s.Original != nil && s.Original.Scope == ScopeLocal {
				s.Original.Assigned = true
			}
			s = s.Original
		}
	case ScopeGlobal:
		c.emit(nd, OpSetGlobal, symbol.Index)
		symbol.Assigned = true
	default:
		return c.Errorf(nd, "unresolved reference %q", ident)
	}
	return nil
}

func (c *Compiler) compileDefineAssign(
	nd ast.Node,
	lhs node.Expr,
	keyword token.Token,
	op token.Token,
	allowRedefine bool,
) error {
	ident, identExpr, selectors := resolveAssignLHS(lhs)
	owners := assignOwners(lhs)
	// a selector with `end` (`a[end] = v`): the last index of what it indexes,
	// evaluated again for it
	compileSel := func(i int) error {
		if usesIndexEnd(selectors[i]) {
			return c.withOwner(owners[i], func() error { return c.Compile(selectors[i]) })
		}
		return c.Compile(selectors[i])
	}

	numSel := len(selectors)
	if numSel == 0 && op == token.Define {
		return c.compileDefine(nd, ident, allowRedefine, keyword)
	} else if _, ok := identExpr.(*node.ModuleLit); ok {
		c.emit(nd, OpModule)
	} else if _, ok := identExpr.(*node.GlobalsLit); ok {
		c.emit(nd, OpGlobals)
	} else if _, ok := identExpr.(*node.EnvLit); ok {
		// `env.X = v` : the value is already on the stack. A single static key
		// (`env.NAME`) uses the dedicated OpEnvSet; other shapes (`env[expr] = v`,
		// `env.a.b = v`) fall back to the generic OpEnv + OpSetIndex path.
		if numSel == 1 {
			if s, ok := selectors[0].(*node.StrLit); ok {
				c.emit(nd, OpEnvSet, c.addConstant(Str(s.Value())))
				return nil
			}
		}
		c.emit(nd, OpEnv)
	} else {
		symbol, err := c.requireSymbol(nd, ident)
		if err != nil {
			return err
		}

		if numSel == 0 {
			return c.compileAssign(nd, symbol, ident)
		}

		// get indexes until last one and set the value to the last index
		switch symbol.Scope {
		case ScopeLocal:
			c.emit(nd, OpGetLocal, symbol.Index)
		case ScopeFree:
			c.emit(nd, OpGetFree, symbol.Index)
		case ScopeGlobal:
			c.emit(nd, OpGetGlobal, symbol.Index)
		default:
			return c.Errorf(nd, "unexpected scope %q for symbol %q",
				symbol.Scope, ident)
		}
	}

	if numSel > 1 {
		for i := 0; i < numSel-1; i++ {
			if err := compileSel(i); err != nil {
				return err
			}
		}
		c.emit(nd, OpGetIndex, numSel-1)
	}

	if err := compileSel(numSel - 1); err != nil {
		return err
	}

	c.emit(nd, OpSetIndex)
	return nil
}

// assignOwners are, for each selector of resolveAssignLHS, what it selects
// from.
func assignOwners(expr node.Expr) []node.Expr {
	switch term := expr.(type) {
	case *node.SelectorExpr:
		return append(assignOwners(term.X), term.X)
	case *node.IndexExpr:
		return append(assignOwners(term.X), term.X)
	}
	return nil
}

func resolveAssignLHS(expr node.Expr) (name string, nameExpr node.Expr, selectors []node.Expr) {
	switch term := expr.(type) {
	case *node.SelectorExpr:
		name, nameExpr, selectors = resolveAssignLHS(term.X)
		selectors = append(selectors, term.Sel)
	case *node.IndexExpr:
		name, nameExpr, selectors = resolveAssignLHS(term.X)
		selectors = append(selectors, term.Index)
	case *node.IdentExpr:
		name = term.Name
		nameExpr = term
	case *node.ModuleLit:
		name = term.String()
		nameExpr = term
	case *node.GlobalsLit:
		name = term.String()
		nameExpr = term
	case *node.EnvLit:
		name = term.String()
		nameExpr = term
	}
	return
}

func (c *Compiler) compileBranchStmt(nd *node.BranchStmt) error {
	switch nd.Token {
	case token.Break:
		curLoop := c.currentLoop()
		if curLoop == nil {
			return c.Errorf(nd, "break not allowed outside loop")
		}

		var pos int
		if curLoop.lastTryCatchIndex == c.tryCatchIndex {
			pos = c.emit(nd, OpJump, 0)
		} else {
			c.emit(nd, OpFinalizer, curLoop.lastTryCatchIndex+1)
			pos = c.emit(nd, OpJump, 0)
		}
		curLoop.breaks = append(curLoop.breaks, pos)
	case token.Continue:
		curLoop := c.currentLoop()
		if curLoop == nil {
			return c.Errorf(nd, "continue not allowed outside loop")
		}

		var pos int
		if curLoop.lastTryCatchIndex == c.tryCatchIndex {
			pos = c.emit(nd, OpJump, 0)
		} else {
			c.emit(nd, OpFinalizer, curLoop.lastTryCatchIndex+1)
			pos = c.emit(nd, OpJump, 0)
		}
		curLoop.continues = append(curLoop.continues, pos)
	default:
		return c.Errorf(nd, "invalid branch statement: %s", nd.Token.String())
	}
	return nil
}

func (c *Compiler) compileBlockStmt(nd *node.BlockStmt) error {
	if len(nd.Stmts) == 0 {
		return nil
	}

	// desugar block-scoped `deferb` by wrapping the block in the deferb runner
	if stmtsHaveDeferb(nd.Stmts) {
		wrapped, err := c.wrapDeferbBlock(nd.Stmts)
		if err != nil {
			return err
		}
		nd.Stmts = wrapped
	}

	c.symbolTable = c.symbolTable.Fork(true)
	if err := c.compileStmts(nd.Stmts...); err != nil {
		return err
	}

	c.symbolTable = c.symbolTable.Parent(false)
	return nil
}

func (c *Compiler) compileReturn(nd *node.Return) error {
	// Inside an expression-context match's block arm, `return <expr>` yields the
	// match's value: push the value (or nil), run any try finalizer, and jump to
	// the match's end — a plain jump, no function-return. (Nested function bodies
	// compile in a fork with an empty match stack, so their `return` is normal.)
	if m := c.currentMatchExpr(); m != nil && !nd.Assign {
		if nd.Result != nil {
			if err := c.Compile(nd.Result); err != nil {
				return err
			}
		} else {
			c.emit(nd, OpNil)
		}
		if c.tryCatchIndex > m.lastTryCatchIndex {
			c.emit(nd, OpFinalizer, m.lastTryCatchIndex+1)
		}
		m.yields = append(m.yields, c.emit(nd, OpJump, 0))
		return nil
	}

	if nd.Result == nil {
		if c.checkReturn {
			c.emit(nd, OpNil)
			c.emit(nd, OpCheckReturn)
		}
		if c.tryCatchIndex > -1 {
			c.emit(nd, OpFinalizer, 0)
		}
		if c.checkReturn {
			c.emit(nd, OpReturn, 1)
			return nil
		}
		c.emit(nd, OpReturn, 0)
		return nil
	}

	if nd.Assign {
		switch t := nd.Result.(type) {
		case *node.IdentExpr:
			symbol, err := c.requireSymbol(nd, t.Name)
			if err != nil {
				return err
			}
			c.emit(nd, OpSetReturn, symbol.Index)
		case *node.ModuleLit:
			c.emit(nd, OpSetReturnModule)
		default:
			return c.Errorf(nd, "return of assign require Ident|ModuleLit")
		}
	} else {
		if err := c.Compile(nd.Result); err != nil {
			return err
		}
		if c.checkReturn {
			// before the finalizers: caught by the function's own try, as
			// `return x :: T` is
			c.emit(nd, OpCheckReturn)
		}
		if c.tryCatchIndex > -1 {
			c.emit(nd, OpFinalizer, 0)
		}

		c.emit(nd, OpReturn, 1)
	}
	return nil
}

func (c *Compiler) compileForStmt(stmt *node.ForStmt) error {
	c.symbolTable = c.symbolTable.Fork(true)
	defer func() {
		c.symbolTable = c.symbolTable.Parent(false)
	}()

	// init statement
	if stmt.Init != nil {
		if err := c.Compile(stmt.Init); err != nil {
			return err
		}
	}

	// pre-condition position
	preCondPos := len(c.instructions)

	// condition expression
	postCondPos := -1
	if stmt.Cond != nil {
		if err := c.Compile(stmt.Cond); err != nil {
			return err
		}
		// condition jump position
		postCondPos = c.emit(stmt, OpJumpFalsy, 0)
	}

	// enter loop
	loop := c.enterLoop()

	// body statement
	if err := c.Compile(stmt.Body); err != nil {
		c.leaveLoop()
		return err
	}

	c.leaveLoop()

	// post-body position
	postBodyPos := len(c.instructions)

	// post statement
	if stmt.Post != nil {
		if err := c.Compile(stmt.Post); err != nil {
			return err
		}
	}

	// back to condition
	c.emit(stmt, OpJump, preCondPos)

	// post-statement position
	postStmtPos := len(c.instructions)
	if postCondPos >= 0 {
		c.changeOperand(postCondPos, postStmtPos)
	}

	// update all break/continue jump positions
	for _, pos := range loop.breaks {
		c.changeOperand(pos, postStmtPos)
	}

	for _, pos := range loop.continues {
		c.changeOperand(pos, postBodyPos)
	}
	return nil
}

func (c *Compiler) compileForInStmt(stmt *node.ForInStmt) error {
	c.symbolTable = c.symbolTable.Fork(true)
	defer func() {
		c.symbolTable = c.symbolTable.Parent(false)
	}()

	// for-in statement is compiled like following:
	//   when ARG is iterable:
	//     :it := iterator(ARG)
	//     for :it.next()  {
	//       k, v := :it.get()  // set locals
	//
	//       ... body ...
	//     }
	//     :it.endLoop()
	//
	//   when ARG is iterator:
	//     :it := ARG
	//     for :it.next()  {
	//       k, v := :it.get()  // set locals
	//
	//       ... body ...
	//     }
	//
	// ":it" is a local variable but it will not conflict with other user variables
	// because character ":" is not allowed in the variable names.

	// init
	//   :it = iterator(iterable)
	itSymbol, exists := c.symbolTable.DefineLocal(":it")
	if exists {
		return c.Errorf(stmt, ":it redeclared in this block")
	}

	if err := c.Compile(stmt.Iterable); err != nil {
		return err
	}

	c.emit(stmt, OpIterInit)
	c.emit(stmt, OpDefineLocal, itSymbol.Index)

	var (
		iterNextElsePos,
		truePos,
		falsePos int
	)

	if stmt.Else != nil {
		c.emit(stmt, OpGetLocal, itSymbol.Index)
		iterNextElsePos = c.emit(stmt, OpIterNextElse, 0, 0)
	}

	// pre-condition position
	preCondPos := len(c.instructions)

	// condition
	//  :it.Next()
	c.emit(stmt, OpGetLocal, itSymbol.Index)
	c.emit(stmt, OpIterNext)

	// condition jump position
	postCondPos := c.emit(stmt, OpJumpFalsy, 0)

	if stmt.Else != nil {
		truePos = len(c.instructions)
		defer func() {
			c.changeOperand(iterNextElsePos, truePos, falsePos)
		}()
	}

	// enter loop
	loop := c.enterLoop()

	// assign key variable
	if stmt.Key.Name != "_" {
		keySymbol, exists := c.symbolTable.DefineLocal(stmt.Key.Name)
		if exists {
			return c.Errorf(stmt, "%q redeclared in this block", stmt.Key.Name)
		}
		c.emit(stmt, OpGetLocal, itSymbol.Index)
		c.emit(stmt, OpIterKey)
		keySymbol.Assigned = true
		c.emit(stmt, OpDefineLocal, keySymbol.Index)
	}

	// assign value variable
	if stmt.Value.Name != "_" {
		valueSymbol, exists := c.symbolTable.DefineLocal(stmt.Value.Name)
		if exists {
			return c.Errorf(stmt, "%q redeclared in this block", stmt.Value.Name)
		}
		c.emit(stmt, OpGetLocal, itSymbol.Index)
		c.emit(stmt, OpIterValue)
		valueSymbol.Assigned = true
		c.emit(stmt, OpDefineLocal, valueSymbol.Index)
	}

	// body statement
	if err := c.Compile(stmt.Body); err != nil {
		c.leaveLoop()
		return err
	}

	c.leaveLoop()

	// post-body position
	postBodyPos := len(c.instructions)

	// back to condition
	c.emit(stmt, OpJump, preCondPos)

	// else stmt
	if stmt.Else != nil {
		falsePos = len(c.instructions)
		if err := c.Compile(stmt.Else); err != nil {
			return err
		}
	}

	// post-statement position
	postStmtPos := len(c.instructions)
	c.changeOperand(postCondPos, postStmtPos)

	// update all break/continue jump positions
	for _, pos := range loop.breaks {
		c.changeOperand(pos, postStmtPos)
	}

	for _, pos := range loop.continues {
		c.changeOperand(pos, postBodyPos)
	}
	return nil
}

func (c *Compiler) compileFuncStmt(nd *node.FuncStmt) (err error) {
	if nd.Func.Type.NameExpr == nil {
		return c.Errorf(nd, "func stmt require ident")
	}

	if err = c.Compile(&node.CallExpr{
		Func: node.EIdent(TFunc.Name(), nd.Pos()),
		CallArgs: node.CallArgs{
			Args: node.CallExprPositionalArgs{
				Values: []node.Expr{nd.Func},
			},
		},
	}); err != nil {
		return
	}

	return c.compileDefineAssign(nd, nd.Func.Type.NameExpr, token.Const, token.Define, false)
}

func (c *Compiler) compileFuncExpr(nd *node.FuncExpr) error {
	body := nd.Body
	if body == nil {
		if nd.BodyExpr == nil {
			return c.Errorf(nd, "func does not have body or body expression")
		}
		body = &node.BlockStmt{
			Stmts: []node.Stmt{
				&node.ReturnStmt{
					Return: node.Return{
						ReturnPos: nd.BodyExpr.Pos(),
						Result:    nd.BodyExpr,
					},
				},
			},
		}
	}

	return c.compileFunc(nd, nd.Type, body)
}

func (c *Compiler) compileComputedExpr(nd *node.ComputedExpr) (err error) {
	stmts := nd.Stmts
	switch t := stmts[len(stmts)-1].(type) {
	case *node.IncDecStmt:
		// A trailing postfix `n++` / `n--` yields the value BEFORE the change
		// (post-increment semantics; the prefix `++n` / `--n`, a UnaryExpr, yields
		// the new value via the ExprStmt case below). Save the operand, apply the
		// in/decrement, then return the saved (old) value.
		tmp := node.EIdent("$postincdec", t.Pos())
		save := &node.AssignStmt{
			TokenPos: t.Pos(),
			Token:    token.Define,
			LHS:      []node.Expr{tmp},
			RHS:      []node.Expr{t.Expr},
		}
		stmts = append(stmts[:len(stmts)-1], save, t,
			&node.ReturnStmt{Return: node.Return{Result: tmp}})
	case *node.ExprStmt:
		stmts = append(stmts[:len(stmts)-1], &node.ReturnStmt{Return: node.Return{Result: t.Expr}})
	}
	if err = c.Compile(&node.FuncExpr{
		Body: &node.BlockStmt{Stmts: stmts},
	}); err != nil {
		return
	}
	c.emit(nd, OpComputedValue)
	return
}

func (c *Compiler) compileMethodExpr(nd *node.MethodExpr) error {
	var (
		nameExpr node.Expr
		methods  node.Exprs
	)

	switch t := nd.Expr.(type) {
	case *node.FuncExpr:
		nameExpr = t.Type.NameExpr
		oldType := *t.Type

		defer func() {
			*t.Type = oldType
		}()

		t.Type.NameExpr = nil
		methods = append(methods, t)
	case *node.FuncWithMethodsExpr:
		nameExpr = t.NameExpr
		methods = t.Funcs()
	}

	// Fast path: no method captures the previous implementation via a `$old`
	// first parameter, so the whole run compiles through the grouped path.
	if !anyOldParamMethod(methods) {
		return c.compileAddMethodsExpr(nd, nameExpr, methods...)
	}

	// A `$old` method must bind the pre-override method in its own scope, so emit
	// each method individually, discarding the intermediate target value and
	// leaving a single result (the target) on the stack.
	for i, m := range methods {
		if fe, ok := oldParamMethod(m); ok {
			if err := c.compileOldOverrideMethod(nd, nameExpr, fe); err != nil {
				return err
			}
		} else if err := c.compileAddMethodsExpr(nd, nameExpr, m); err != nil {
			return err
		}
		if i < len(methods)-1 {
			c.emit(nd, OpPop)
		}
	}
	return nil
}

// oldParamMethod reports whether m is a method whose first positional parameter
// is the special `$old` marker (which captures the method being overridden).
func oldParamMethod(m node.Expr) (*node.FuncExpr, bool) {
	fe, _ := m.(*node.FuncExpr)
	if fe == nil || fe.Type == nil {
		return nil, false
	}
	vals := fe.Type.Params.Args.Values
	if len(vals) > 0 && vals[0].Ident != nil && vals[0].Ident.Name == "$old" {
		return fe, true
	}
	return fe, false
}

func anyOldParamMethod(methods []node.Expr) bool {
	for _, m := range methods {
		if _, ok := oldParamMethod(m); ok {
			return true
		}
	}
	return false
}

// compileOldOverrideMethod compiles `met ~x($old, <params>) { body }` by
// capturing the method x currently dispatches to for <params> into a scope-local
// `$old`, then adding the new method (without the `$old` parameter) whose body
// closes over `$old`. It desugars to:
//
//	$old := gad.methodFromArgs(x, <param types>)
//	met ~x(<params>) { body }   // body references $old as a free variable
func (c *Compiler) compileOldOverrideMethod(nd node.Node, nameExpr node.Expr, fe *node.FuncExpr) (err error) {
	c.symbolTable = c.symbolTable.Fork(true)
	defer func() {
		c.symbolTable = c.symbolTable.Parent(false)
	}()

	values := fe.Type.Params.Args.Values
	realParams := values[1:]

	// gad.methodFromArgs(<target>, <one type per real param>)
	c.emit(nd, OpGetBuiltin, int(BuiltinMethodFromArgs))
	if err = c.Compile(nameExpr); err != nil {
		return
	}
	for _, p := range realParams {
		if len(p.Type) == 0 {
			c.emit(nd, OpGetBuiltin, int(BuiltinAny))
		} else if err = c.Compile(p.Type[0].Expr); err != nil {
			return
		}
	}
	c.emit(nd, OpCall, len(realParams)+1, 0)

	sym, exists := c.symbolTable.DefineLocal("$old")
	if exists {
		c.emit(nd, OpSetLocal, sym.Index)
	} else {
		c.emit(nd, OpDefineLocal, sym.Index)
	}

	// Strip the `$old` marker so the compiled method has only the real params;
	// restore afterwards to keep the AST reusable (e.g. optimizer re-compiles).
	fe.Type.Params.Args.Values = realParams
	defer func() { fe.Type.Params.Args.Values = values }()

	return c.compileAddMethodsExpr(nd, nameExpr, fe)
}

func (c *Compiler) compileAddMethodsExpr(nd node.Node, nameExpr node.Expr, methods ...node.Expr) (err error) {
	defer c.pushSelector()()
	expr, selectors := resolveSelectorExprs(nameExpr)

	// overrideOf reports whether a method was declared `met ~…`, so re-adding an
	// existing signature replaces it (OpAddMethodOverride) instead of erroring.
	overrideOf := func(m node.Expr) bool {
		fe, _ := m.(*node.FuncExpr)
		return fe != nil && fe.Override
	}
	addMethodOp := func(override bool) Opcode {
		if override {
			return OpAddMethodOverride
		}
		return OpAddMethod
	}

	// `met module.NAME(...)` on a builtin namespace member (e.g. gad.binOp)
	// resolves to the single qualified builtin so the method is added to the
	// same object the VM dispatches against, rather than to the namespace dict
	// member (which build() does not keep identical to the enum object).
	builtinIdx := -1
	if ident, ok := expr.(*node.IdentExpr); ok && len(selectors) == 1 {
		if sel, _ := selectors[0].(*node.StrLit); sel != nil {
			if base, ok := c.symbolTable.Resolve(ident.Name); ok && base.Scope == ScopeBuiltin {
				if sym, ok := c.symbolTable.Resolve(ident.Name + "." + sel.Value()); ok &&
					sym.Scope == ScopeBuiltin {
					builtinIdx = sym.Index
				}
			}
		}
	}

	// emitGroup compiles the target, a run of methods sharing the same override
	// flag, and the matching add-method opcode.
	emitGroup := func(group []node.Expr, override bool) error {
		if builtinIdx >= 0 {
			c.emit(nd, OpGetBuiltin, builtinIdx)
			for _, method := range group {
				if err := c.Compile(method); err != nil {
					return err
				}
			}
			c.emit(nd, addMethodOp(override), 0, len(group))
			return nil
		}
		if err := c.Compile(expr); err != nil {
			return err
		}
		for _, selector := range selectors {
			if err := c.Compile(selector); err != nil {
				return err
			}
		}
		for _, method := range group {
			if err := c.Compile(method); err != nil {
				return err
			}
		}
		c.emit(nd, addMethodOp(override), len(selectors), len(group))
		return nil
	}

	// Group consecutive methods by override flag so a mixed block such as
	// `met NAME { ~(a){} (b){} }` emits one opcode per run.
	for i := 0; i < len(methods); {
		override := overrideOf(methods[i])
		j := i + 1
		for j < len(methods) && overrideOf(methods[j]) == override {
			j++
		}
		if err = emitGroup(methods[i:j], override); err != nil {
			return err
		}
		i = j
	}
	return nil
}

// implicitReturnStmts gives a closure block `(…) => { … }` its implicit value,
// Julia-style — a block is worth its last evaluated expression: when the last
// statement is an expression it becomes a `return` of it; an assignment to plain
// variables is worth the assigned value(s); and the rule applies recursively to
// the statements that END in a block — a nested `{ … }`, every branch of an
// `if` / `else if` / `else`, and the `try` and `catch` bodies of a `try` (its
// `finally` never supplies the value). An `if` whose taken branch is missing, a
// loop, or any other statement in the last position yields nil (Julia's
// `nothing`). The statements are rewritten on shallow
// copies, so the parsed AST (shared with the formatter and tooling) is left
// untouched.
func implicitReturnStmts(stmts node.Stmts) node.Stmts {
	l := len(stmts)
	if l == 0 {
		return stmts
	}
	last := implicitReturnStmt(stmts[l-1])
	if last == stmts[l-1] {
		return stmts
	}
	out := append(node.Stmts(nil), stmts...)
	out[l-1] = last
	return out
}

// implicitReturnStmt rewrites one statement in the last position of a closure
// block (see implicitReturnStmts), returning it unchanged when it has no value.
func implicitReturnStmt(st node.Stmt) node.Stmt {
	switch t := st.(type) {
	case *node.ExprStmt:
		return &node.ReturnStmt{Return: node.Return{ReturnPos: t.Pos(), Result: t.Expr}}
	case *node.AssignStmt:
		// Julia-style, an assignment is worth the value it assigns: run it, then
		// return the target (an array of them for `a, b := …`). Only plain
		// variable targets qualify — a selector/index or a destructuring pattern
		// keeps the nil value.
		var targets []node.Expr
		for _, lhs := range t.LHS {
			id, ok := lhs.(*node.IdentExpr)
			if !ok || id.Name == "_" {
				return st
			}
			targets = append(targets, &node.IdentExpr{Name: id.Name, NamePos: id.NamePos})
		}
		var result node.Expr = targets[0]
		if len(targets) > 1 {
			result = &node.ArrayExpr{Elements: targets, LBrack: t.Pos(), RBrack: t.End()}
		}
		return &node.BlockStmt{Stmts: node.Stmts{t, &node.ReturnStmt{Return: node.Return{ReturnPos: t.Pos(), Result: result}}}}
	case *node.BlockStmt:
		if b := implicitReturnBlock(t); b != t {
			return b
		}
	case *node.IfStmt:
		body := implicitReturnBlock(t.Body)
		els := t.Else
		if els != nil {
			els = implicitReturnStmt(els)
		}
		if body != t.Body || els != t.Else {
			cp := *t
			cp.Body, cp.Else = body, els
			return &cp
		}
	case *node.TryStmt:
		body := implicitReturnBlock(t.Body)
		catch := t.Catch
		if catch != nil {
			if cb := implicitReturnBlock(catch.Body); cb != catch.Body {
				cc := *catch
				cc.Body = cb
				catch = &cc
			}
		}
		if body != t.Body || catch != t.Catch {
			cp := *t
			cp.Body, cp.Catch = body, catch
			return &cp
		}
	}
	return st
}

// implicitReturnBlock applies implicitReturnStmts to a block, copying it only
// when its last statement changes.
func implicitReturnBlock(b *node.BlockStmt) *node.BlockStmt {
	if b == nil {
		return nil
	}
	stmts := implicitReturnStmts(b.Stmts)
	if len(stmts) > 0 && len(b.Stmts) > 0 && stmts[len(stmts)-1] == b.Stmts[len(b.Stmts)-1] {
		return b
	}
	cp := *b
	cp.Stmts = stmts
	return &cp
}

func (c *Compiler) compileClosureLit(nd *node.ClosureExpr) error {
	var stmts []node.Stmt
	if b, ok := nd.Body.(*node.BlockExpr); ok {
		// The block's value is its last expression (see implicitReturnStmts).
		stmts = implicitReturnStmts(b.Stmts)
	} else {
		stmts = append(stmts, &node.ReturnStmt{Return: node.Return{Result: nd.Body}})
	}
	return c.compileFunc(nd, &node.FuncType{FuncHeader: node.FuncHeader{TypeParams: nd.TypeParams, Params: nd.Params, Return: nd.Return}}, &node.BlockStmt{Stmts: stmts})
}

func (c *Compiler) compileFunc(nd ast.Node, typ *node.FuncType, body *node.BlockStmt) (err error) {
	var (
		params      []*Param
		namedParams []*NamedParam
		returnTypes []*ReturnVar
		st          = c.symbolTable.Fork(false)
	)

	// the type parameters (issue #23): each a hidden local of the scope around
	// the function holding its type — its constraint —, captured by it
	var (
		typeParamNames []string
		deps           *typeDepsState
	)
	if typ != nil && len(typ.TypeParams) > 0 {
		saved := c.typeParamCells
		cells := make(map[string]string, len(saved)+len(typ.TypeParams))
		for k, v := range saved {
			cells[k] = v
		}
		for _, tp := range typ.TypeParams {
			hidden := fmt.Sprintf("%s%d.%s", typeParamMark, len(c.constants), tp.Ident.Name)
			var constraint node.Expr
			switch len(tp.Type) {
			case 0:
				constraint = node.EIdent("any", tp.Pos())
			case 1:
				constraint = tp.Type[0].Expr
			default:
				constraint = &node.TypeUnionExpr{TypePos: tp.Pos(), Types: tp.Type}
			}
			// resolved without the type parameters of this function
			if err = c.Compile(constraint); err != nil {
				return
			}
			sym, _ := c.symbolTable.DefineLocal(hidden)
			c.emit(nd, OpDefineLocal, sym.Index)
			cells[tp.Ident.Name] = hidden
			typeParamNames = append(typeParamNames, hidden)
		}
		c.typeParamCells = cells
		deps = &typeDepsState{}
		for _, tp := range typ.TypeParams {
			deps.names = append(deps.names, tp.Ident.Name)
		}
		savedDeps := c.typeDeps
		c.typeDeps = deps
		defer func() { c.typeParamCells = saved; c.typeDeps = savedDeps }()
	}

	if typ != nil {

		for _, ident := range typ.Params.Args.Values {
			p := &Param{}
			if p.Name, p.TypesSymbols, err = c.paramSymbolsOfTypedIdent(nd, ident); err != nil {
				return
			}
			params = append(params, p)
		}

		if typ.Params.Args.Var != nil {
			p := &Param{Var: true}
			if p.Name, p.TypesSymbols, err = c.paramSymbolsOfTypedIdent(nd, typ.Params.Args.Var); err != nil {
				return
			}
			params = append(params, p)
		}

		for i, name := range typ.Params.NamedArgs.Names {
			p := &NamedParam{}
			if p.Name, p.TypesSymbols, err = c.paramSymbolsOfTypedIdent(nd, name); err != nil {
				return
			}

			if v := typ.Params.NamedArgs.Values[i]; v != nil {
				p.Value = v.String()
			}

			namedParams = append(namedParams, p)
		}

		if typ.Params.NamedArgs.Var != nil {
			p := &NamedParam{
				Name:         typ.Params.NamedArgs.Var.Name,
				Var:          true,
				TypesSymbols: make(ParamType, 0),
			}
			namedParams = append(namedParams, p)
		}

		if err = st.DefineParams(NewParams(params...), NewNamedParams(namedParams...)); err != nil {
			return
		}

		if count := len(typ.Params.NamedArgs.Values); count > 0 {
			body.Stmts = append(c.helperBuildKwargsStmts(count, func(index int) (name *node.IdentExpr, value node.Expr) {
				ident := typ.Params.NamedArgs.Names[index].Ident
				return ident, typ.Params.NamedArgs.Values[index]
			}), body.Stmts...)
		}

		if returnTypes, err = c.returnTypesOf(nd, typ.Return); err != nil {
			return
		}
	}

	// the body is not the signature: a type it computes is computed where
	// it is, from the type parameters' cells
	if deps != nil {
		c.typeDeps = nil
	}
	fork := c.fork(c.file, c.moduleMap, st)

	if typ != nil {
		fork.variadic = typ.Params.Args.Var != nil
		fork.checkReturn = returnTypeChecked(returnTypes)
	}

	// desugar `defer` by wrapping the body in the defer runner; mark the
	// original body claimed so the inner $__body thunk is not re-wrapped
	if !body.DeferClaimed && stmtsHaveDefer(body.Stmts) {
		body.DeferClaimed = true
		if body, err = c.wrapDeferBody(body); err != nil {
			return err
		}
	}

	if err := fork.Compile(body); err != nil {
		return err
	}

	// A parameter/return type may name an enclosing local (or free) variable —
	// e.g. `f := func(v MyType) …` where MyType is a local of the outer scope, or
	// a class method whose type names its own class. Such a type symbol was
	// resolved above against the outer compiler `c`, so it carries ScopeLocal/
	// ScopeFree relative to the *caller's* frame; at call time ParamTypes would
	// read it from the wrong frame. Capture it into THIS function's free
	// variables (via st) so paramTypeSymbolValue reads it from o.Free instead.
	//
	// Only free variables referenced by the body gate method eligibility: a
	// closure that captures live body state cannot be registered as a class
	// method. Type-only captures do not carry such state, so they must not flip
	// AllowMethods — otherwise a method typing its own class becomes anonymous.
	bodyFreeCount := len(st.FreeSymbols())
	var captureTypeSymbol func(sym *SymbolInfo) *SymbolInfo
	captureTypeSymbol = func(sym *SymbolInfo) *SymbolInfo {
		if sym != nil && sym.Scope == ScopeConstant {
			// `[]T`, `[n]int`, `*T`: a structural type naming such variables
			// is copied with them captured the same way (a constant of the
			// fork: its constants are the ones c takes back)
			return fork.captureStructuralType(sym, captureTypeSymbol)
		}
		if sym == nil || (sym.Scope != ScopeLocal && sym.Scope != ScopeFree) {
			return sym
		}
		if s, ok := st.Resolve(sym.Name); ok {
			return &s.SymbolInfo
		}
		return sym
	}
	for _, p := range params {
		// The compiler-injected `this` receiver of a class method is the class
		// instance itself — deducible from dispatch, so its type never needs
		// runtime validation (methods also dispatch with SkipValidation). Its declared
		// type names the enclosing `cls` (define-callback) local; capturing that
		// would needlessly turn the method into a closure and make it
		// unregistrable (an anonymous method). Leave the receiver uncaptured.
		if p.Name == "this" {
			continue
		}
		for i, sym := range p.TypesSymbols {
			p.TypesSymbols[i] = captureTypeSymbol(sym)
		}
	}
	for _, p := range namedParams {
		for i, sym := range p.TypesSymbols {
			p.TypesSymbols[i] = captureTypeSymbol(sym)
		}
	}
	for _, rt := range returnTypes {
		for i, sym := range rt.TypesSymbols {
			rt.TypesSymbols[i] = captureTypeSymbol(sym)
		}
	}

	// the closures computing the signature's types from the type parameters:
	// captured, so that binding the function computes them again
	for _, hidden := range typeParamNames {
		st.Resolve(hidden)
	}
	if deps != nil {
		for _, d := range deps.deps {
			st.Resolve(d.thunk)
		}
	}
	freeSymbols := fork.symbolTable.FreeSymbols()
	for _, s := range freeSymbols {
		switch s.Scope {
		case ScopeLocal:
			c.emit(nd, OpGetLocalPtr, s.Index)
		case ScopeFree:
			c.emit(nd, OpGetFreePtr, s.Index)
		}
	}

	bc := fork.Bytecode()
	bc.Main.module = c.module
	bc.Main.ReturnVars = returnTypes
	for i, hidden := range typeParamNames {
		for j, s := range freeSymbols {
			if s.Name == hidden {
				bc.Main.TypeParams = append(bc.Main.TypeParams, FuncTypeParam{Name: typ.TypeParams[i].Ident.Name, Free: j})
			}
		}
	}
	if deps != nil {
		for _, d := range deps.deps {
			dep := FuncTypeDep{Free: -1, Thunk: -1}
			for j, s := range freeSymbols {
				switch s.Name {
				case d.computed:
					dep.Free = j
				case d.thunk:
					dep.Thunk = j
				}
			}
			if dep.Free >= 0 && dep.Thunk >= 0 {
				bc.Main.TypeDeps = append(bc.Main.TypeDeps, dep)
			}
		}
	}

	if typ != nil {
		if typ.NameExpr != nil {
			bc.Main.FuncName = typ.Name()
		}
	}

	// A `[k=v, …]` metadata block on the func declaration compiles to a
	// KeyValueArray attached to the CompiledFunction, read as `fn.@meta`.
	if fe, ok := nd.(*node.FuncExpr); ok && fe.Meta != nil {
		if bc.Main.Meta, err = c.evalMeta(fe, fe.Meta); err != nil {
			return err
		}
	}

	if bc.Main.NumLocals > 256 {
		return c.error(nd, ErrSymbolLimit)
	}

	c.constants = bc.Constants

	if bodyFreeCount > 0 {
		bc.Main.AllowMethods = false
	}

	index := c.addConstant(bc.Main)

	if bc.Main.FuncName == "" {
		bc.Main.FuncName = c.newAnonymousFuncName()
	}

	if len(freeSymbols) > 0 {
		c.emit(nd, OpClosure, index, len(freeSymbols))
	} else {
		c.emit(nd, OpConstant, index)
	}
	return nil
}

func (c *Compiler) compileFuncWithMethodsStmt(nd *node.FuncWithMethodsStmt) error {
	call, err := c.funcWithMethodsCall(&nd.FuncWithMethodsExpr)
	if err != nil {
		return err
	}
	name, _ := nd.NameExpr.(*node.IdentExpr)
	return c.Compile(&node.DeclStmt{
		Decl: &node.GenDecl{
			Tok: token.Const,
			Specs: []node.Spec{
				&node.ValueSpec{
					Idents: []*node.IdentExpr{name},
					Values: []node.Expr{call},
				},
			},
		},
	})
}

func (c *Compiler) compileFuncWithMethodsExpr(nd *node.FuncWithMethodsExpr) error {
	call, err := c.funcWithMethodsCall(nd)
	if err != nil {
		return err
	}
	return c.Compile(call)
}

// funcWithMethodsCall is the `Func(name, methods…; meta=[…])` call a
// function of several methods compiles to: its name, its methods, its
// `[k=v, …]` metadata (read as `fn.@meta`).
func (c *Compiler) funcWithMethodsCall(nd *node.FuncWithMethodsExpr) (*node.CallExpr, error) {
	if len(nd.Methods) == 0 {
		return nil, c.Errorf(nd, "funcWithMethods does not have methods")
	}

	args := make(node.Exprs, len(nd.Methods)+1)

	if nd.NameExpr != nil {
		name, _ := nd.NameExpr.(*node.IdentExpr)
		if name == nil {
			return nil, c.Errorf(nd, "require NameExpr as *Ident")
		}
		args[0] = node.Str(name.String(), name.NamePos)
	} else {
		args[0] = node.Str("", 0)
	}

	for i, m := range nd.Methods {
		args[i+1] = m.Func()
	}

	call := &node.CallExpr{
		Func: node.EIdent(BuiltinFunc.String(), nd.Pos()),

		CallArgs: node.CallArgs{
			Args: node.CallExprPositionalArgs{
				Values: args,
			},
		},
	}
	if nd.Meta != nil && len(nd.Meta.Elements) > 0 {
		call.NamedArgs.Names = append(call.NamedArgs.Names, &node.NamedArgExpr{Ident: node.EIdent("meta", nd.Pos())})
		call.NamedArgs.Values = append(call.NamedArgs.Values, nd.Meta)
	}
	return call, nil
}

// propCallExpr builds the `Prop(name, methods...)` constructor call that a
// `prop` statement or expression compiles to. The accessor methods are lowered
// to function literals, exactly like func-with-methods.
func (c *Compiler) propCallExpr(nd *node.PropExpr) (*node.CallExpr, error) {
	if len(nd.Methods) == 0 {
		return nil, c.Errorf(nd, "prop does not have methods")
	}

	args := make(node.Exprs, len(nd.Methods)+1)

	if nd.NameExpr != nil {
		name, _ := nd.NameExpr.(*node.IdentExpr)
		if name == nil {
			return nil, c.Errorf(nd, "require NameExpr as *Ident")
		}
		args[0] = node.Str(name.String(), name.NamePos)
	} else {
		args[0] = node.Str("", 0)
	}

	for i, m := range nd.Methods {
		args[i+1] = m.Func()
	}

	return &node.CallExpr{
		Func: node.EIdent(BuiltinProp.String(), nd.Pos()),
		CallArgs: node.CallArgs{
			Args: node.CallExprPositionalArgs{
				Values: args,
			},
		},
	}, nil
}

func (c *Compiler) compilePropStmt(nd *node.PropStmt) error {
	// An anonymous prop statement has nothing to bind to: evaluate it as an
	// expression statement.
	if nd.NameExpr == nil {
		return c.compilePropExpr(&nd.PropExpr)
	}

	name, _ := nd.NameExpr.(*node.IdentExpr)
	if name == nil {
		return c.Errorf(nd, "require NameExpr as *Ident")
	}

	call, err := c.propCallExpr(&nd.PropExpr)
	if err != nil {
		return err
	}

	return c.Compile(&node.DeclStmt{
		Decl: &node.GenDecl{
			Tok: token.Const,
			Specs: []node.Spec{
				&node.ValueSpec{
					Idents: []*node.IdentExpr{name},
					Values: []node.Expr{call},
				},
			},
		},
	})
}

func (c *Compiler) compilePropExpr(nd *node.PropExpr) error {
	call, err := c.propCallExpr(nd)
	if err != nil {
		return err
	}
	return c.Compile(call)
}

// buildMethodInterface compiles a `meti { … }` AST node into a
// *MethodInterface, whose required headers are FuncHeaderObject
// constants. An anonymous interface gets an incremented `meti#N` name.
func (c *Compiler) buildMethodInterface(nd *node.MethodInterfaceExpr) (*MethodInterface, error) {
	name := ""
	if id := nd.NameIdent(); id != nil {
		name = id.Name
	}
	if name == "" {
		name = c.newMethodInterfaceName()
	}
	mi := &MethodInterface{MIName: name}
	for _, h := range nd.Headers {
		fh, err := c.buildFuncHeaderObject(h)
		if err != nil {
			return nil, err
		}
		mi.Headers = append(mi.Headers, fh)
	}
	return mi, nil
}

// compileMethodInterfaceExpr compiles `meti { … }` to a *MethodInterface
// bytecode constant (instead of a runtime MethodInterface(...) builtin call).
func (c *Compiler) compileMethodInterfaceExpr(nd *node.MethodInterfaceExpr) error {
	mi, err := c.buildMethodInterface(nd)
	if err != nil {
		return err
	}
	c.emit(nd, OpConstant, c.addConstant(mi))
	return nil
}

func (c *Compiler) compileMethodInterfaceStmt(nd *node.MethodInterfaceStmt) error {
	// an anonymous `meti { … }` statement is just an expression statement
	if nd.NameExpr == nil {
		return c.compileMethodInterfaceExpr(&nd.MethodInterfaceExpr)
	}
	name, _ := nd.NameExpr.(*node.IdentExpr)
	if name == nil {
		return c.Errorf(nd, "require NameExpr as *Ident")
	}
	// `meti Name { … }` -> `const Name = <the meti constant>`
	return c.Compile(&node.DeclStmt{
		Decl: &node.GenDecl{
			Tok: token.Const,
			Specs: []node.Spec{
				&node.ValueSpec{
					Idents: []*node.IdentExpr{name},
					Values: []node.Expr{&nd.MethodInterfaceExpr},
				},
			},
		},
	})
}

// buildInterface compiles an `interface { … }` AST node into a *Interface
// constant. Field/accessor/method types are stored as compile-time symbols
// (like func-header params, via nameSymbolsOfTypedIdent). A getter/setter/prop
// lowers to an InterfaceProp whose Getter returns and Setter takes the declared
// type. An anonymous interface gets an incremented `ifaces#N` name.
func (c *Compiler) buildInterface(nd *node.InterfaceExpr) (*Interface, error) {
	return c.buildInterfaceParents(nd, true)
}

// buildInterfaceParents builds the interface constant; with symParents its
// `*Parent` spreads are recorded as symbol refs (Extends) resolved lazily — used
// for an inline interface in a type position, which is a pure constant. The
// declaration form (compileInterfaceExpr) passes false and binds the parents at
// run time instead (OpInterfaceExtends), where the interface is declared.
func (c *Compiler) buildInterfaceParents(nd *node.InterfaceExpr, symParents bool) (*Interface, error) {
	name := ""
	if id := nd.NameIdent(); id != nil {
		name = id.Name
	}
	if name == "" {
		name = c.newInterfaceName()
	}
	// an interface written as a type is a constant: members given at run time
	// have no place in it
	if symParents && len(nd.Spreads) > 0 {
		return nil, c.Errorf(nd, "interface %s: **Expr needs an interface declared, not one written as a type", name)
	}
	iface := &Interface{IName: name, Module: c.module, ArrayDepth: nd.ArrayDepth}
	if nd.Rest != nil {
		iface.Rest = nd.Rest.Name
	}
	var err error
	if iface.Meta, err = c.evalMeta(nd, nd.Meta); err != nil {
		return nil, err
	}
	// `interface P []<int|uint>` — an array-of-types interface: its leaf element
	// types compile to the symbols of a pseudo-field named `[]`.
	if len(nd.ElemTypes) > 0 {
		_, syms, err := c.nameSymbolsOfTypedIdent(nd, &node.TypedIdentExpr{
			Ident: node.EIdent("[]", nd.Pos()),
			Type:  nd.ElemTypes,
		})
		if err != nil {
			return nil, err
		}
		iface.Elem = &InterfaceField{Iface: iface, Name: "[]", TypesSymbols: syms}
	}

	// `*A` names a parent; `*[A, B]` lists several (flattened, nesting allowed);
	// `*parents` may also name a variable holding an array of interfaces, which
	// is resolved (and flattened) at run time like any parent symbol.
	var addParent func(parent node.Expr) error
	addParent = func(parent node.Expr) error {
		if arr, ok := parent.(*node.ArrayExpr); ok {
			for _, e := range arr.Elements {
				if err := addParent(e); err != nil {
					return err
				}
			}
			return nil
		}
		id := node.EType(parent).Ident()
		if id == nil {
			return c.Errorf(parent, "interface extends: expected a type reference or an array of them")
		}
		sym, err := c.requireSymbol(id, id.Name)
		if err != nil {
			return err
		}
		iface.Extends = append(iface.Extends, &sym.SymbolInfo)
		return nil
	}
	if symParents {
		for _, parent := range nd.Parents {
			if err := addParent(parent); err != nil {
				return nil, err
			}
		}
	}

	getter := func(mname string, syms ParamType) *FuncHeaderObject {
		return &FuncHeaderObject{FuncName: mname, Module: c.module, Return: Array{&TypedIdent{Name: "_", TypesSymbols: syms}}}
	}
	setter := func(mname string, syms ParamType) *FuncHeaderObject {
		return &FuncHeaderObject{FuncName: mname, Module: c.module, Params: Array{&TypedIdent{Name: "_", TypesSymbols: syms}}}
	}

	for _, m := range nd.Members {
		mname, syms, err := c.nameSymbolsOfTypedIdent(nd, m.Name)
		if err != nil {
			return nil, err
		}
		meta, err := c.evalMeta(nd, m.Meta)
		if err != nil {
			return nil, err
		}
		switch m.Kind {
		case node.IfaceField:
			f := &InterfaceField{Iface: iface, Name: mname, TypesSymbols: syms, Nullable: m.Name.Nullable, Meta: meta}
			if m.Default != nil {
				// a constant goes in the constant; another is computed where
				// the interface is declared (compileInterfaceExpr) — one
				// written as a type is a constant, so its defaults are too
				if v, err := c.metaValue(nd, m.Default); err == nil {
					f.Default = v
				} else if symParents {
					return nil, c.Errorf(m.Default, "interface %s: field %s: the default of an interface written as a type is a constant (declare the interface to compute it)",
						name, mname)
				}
			}
			iface.Fields = append(iface.Fields, f)
		case node.IfaceGet:
			iface.Props = append(iface.Props, &InterfaceProp{Iface: iface, Name: mname, Getter: getter(mname, syms), Meta: meta})
		case node.IfaceSet:
			iface.Props = append(iface.Props, &InterfaceProp{Iface: iface, Name: mname, Setters: []*FuncHeaderObject{setter(mname, syms)}, Meta: meta})
		case node.IfaceProp:
			iface.Props = append(iface.Props, &InterfaceProp{
				Iface: iface, Name: mname,
				Getter:  getter(mname, syms),
				Setters: []*FuncHeaderObject{setter(mname, syms)},
				Meta:    meta,
			})
		}
	}

	for _, m := range nd.Methods {
		im := &InterfaceMethod{Iface: iface, Name: m.NameExpr.Name}
		if im.Meta, err = c.evalMeta(nd, m.Meta); err != nil {
			return nil, err
		}
		for _, h := range m.Headers {
			fh, err := c.buildFuncHeaderObject(h)
			if err != nil {
				return nil, err
			}
			im.Headers = append(im.Headers, fh)
		}
		iface.Methods = append(iface.Methods, im)
	}

	for _, m := range nd.ContextFuncs {
		cf := &InterfaceContextFunc{FnName: m.FnExpr.String()}
		for _, h := range m.Headers {
			fh, hasSelf, err := c.buildCtxFuncHeaderObject(h)
			if err != nil {
				return nil, err
			}
			if !hasSelf {
				return nil, c.Errorf(h, "interface context function %q: header %q must have at least one `@self` param", cf.FnName, h.FuncHeader.String())
			}
			cf.Headers = append(cf.Headers, fh)
		}
		iface.ContextFuncs = append(iface.ContextFuncs, cf)
	}

	return iface, nil
}

// isSelfType reports whether a typed-ident's declared type is the `@self`
// placeholder (a single type ident named "@self").
func isSelfType(ti *node.TypedIdentExpr) bool {
	if len(ti.Type) != 1 {
		return false
	}
	id := ti.Type[0].Ident()
	return id != nil && id.Name == "@self"
}

// buildCtxFuncHeaderObject builds a FuncHeaderObject for an interface
// context-function header. A positional param whose type is `@self` becomes a
// TypedIdent with Self=true (no symbol resolution); other params resolve types
// normally. hasSelf reports whether the header has at least one `@self` param.
func (c *Compiler) buildCtxFuncHeaderObject(nd *node.FuncHeaderExpr) (_ *FuncHeaderObject, hasSelf bool, err error) {
	defer c.withTypeParams(nd.TypeParams)()
	build := func(allowSelf bool, idents ...*node.TypedIdentExpr) (Array, error) {
		out := make(Array, 0, len(idents))
		for _, ti := range idents {
			if ti == nil {
				continue
			}
			if allowSelf && isSelfType(ti) {
				hasSelf = true
				out = append(out, &TypedIdent{Name: ti.Ident.Name, Self: true})
				continue
			}
			name, symbols, err := c.nameSymbolsOfTypedIdent(nd, ti)
			if err != nil {
				return nil, err
			}
			out = append(out, &TypedIdent{Name: name, TypesSymbols: symbols})
		}
		return out, nil
	}

	params, err := build(true, nd.Params.Args.Values...)
	if err != nil {
		return nil, false, err
	}
	if nd.Params.Args.Var != nil {
		v, err := build(true, nd.Params.Args.Var)
		if err != nil {
			return nil, false, err
		}
		params = append(params, v...)
	}
	// Named params and return types do not participate in `@self` matching.
	named, err := build(false, nd.Params.NamedArgs.Names...)
	if err != nil {
		return nil, false, err
	}
	ret, err := build(false, nd.Return...)
	if err != nil {
		return nil, false, err
	}

	name := nd.Name()
	if name == "" {
		name = c.newFuncHeaderName()
	}
	return &FuncHeaderObject{
		FuncName:    name,
		Params:      params,
		NamedParams: named,
		Return:      ret,
		Module:      c.module,
	}, hasSelf, nil
}

// compileInterfaceExpr compiles `interface { … }` to a *Interface bytecode
// constant.
func (c *Compiler) compileInterfaceExpr(nd *node.InterfaceExpr) (err error) {
	// a generic's: the interface, and the types its parameters are there —
	// InterfaceTypeParams(iface, [T=…]), evaluated where it is declared
	if ta := typeArgsExpr(nd.TypeArgs); ta != nil {
		bare := *nd
		bare.TypeArgs = nil
		pos := nd.Pos()
		return c.Compile(&node.CallExpr{
			Func: node.EIdent(BuiltinInterfaceTypeParams.String(), pos),
			CallArgs: node.CallArgs{
				Args: node.CallExprPositionalArgs{Values: []node.Expr{&bare, ta}},
			},
		})
	}
	// `**Expr`: the interface declared without them, then the members each
	// gives added where it is declared — InterfaceSpread(iface, EXPR…).
	if len(nd.Spreads) > 0 {
		bare := *nd
		bare.Spreads = nil
		pos := nd.Pos()
		c.ifaceSpread++
		defer func() { c.ifaceSpread-- }()
		return c.Compile(&node.CallExpr{
			Func: node.EIdent(BuiltinInterfaceSpread.String(), pos),
			CallArgs: node.CallArgs{
				Args: node.CallExprPositionalArgs{Values: append([]node.Expr{&bare}, nd.Spreads...)},
			},
		})
	}
	iface, err := c.buildInterfaceParents(nd, false)
	if err != nil {
		return err
	}
	// field types naming the interface itself or a variable of this frame:
	// InterfaceTypes(<the interface…>, keys, cell…) binds them where it is
	// declared (objects_interface_types.go)
	keys, cells := c.ifaceTypeCaptures(iface)
	if keys != nil {
		c.emit(nd, OpGetBuiltin, int(BuiltinInterfaceTypes))
	}
	c.emit(nd, OpConstant, c.addConstant(iface))
	if keys != nil {
		defer func() {
			if err != nil {
				return
			}
			c.emit(nd, OpConstant, c.addConstant(keys))
			for _, s := range cells {
				if s.Scope == ScopeLocal {
					c.emit(nd, OpGetLocalPtr, s.Index)
				} else {
					c.emit(nd, OpGetFreePtr, s.Index)
				}
			}
			c.emit(nd, OpCall, 2+len(cells), 0)
		}()
	}
	// `*Parent` spreads are evaluated where the interface is declared (so a local
	// parent resolves in the declaring frame, even when the interface is used from
	// a closure) and bound into a runtime copy (OpInterfaceExtends). A parent may
	// be any expression yielding an interface or an array of them: `*A`,
	// `*[A, B]`, `*parents`.
	if n := len(nd.Parents); n > 0 {
		for _, p := range nd.Parents {
			if err = c.Compile(p); err != nil {
				return err
			}
		}
		c.emit(nd, OpInterfaceExtends, n)
	}
	// Context-function members capture their function value where the interface
	// is declared: push the constant template, then each Expr's value, and bind
	// them into a runtime copy (OpInterfaceBind). This makes such an interface a
	// runtime value (not a pure constant) so locals/selectors resolve correctly.
	if n := len(nd.ContextFuncs); n > 0 {
		for _, m := range nd.ContextFuncs {
			if err = c.Compile(m.FnExpr); err != nil {
				return err
			}
		}
		c.emit(nd, OpInterfaceBind, n)
	}
	// the defaults of fields that are no constant — a function, a computed
	// value, an expression —, computed here, where the interface is declared,
	// and bound to its fields (OpInterfaceDefaults)
	n, idx := 0, 0
	for _, m := range nd.Members {
		if m.Kind != node.IfaceField {
			continue
		}
		if m.Default != nil && idx < len(iface.Fields) && iface.Fields[idx].Default == nil {
			c.emit(m.Default, OpConstant, c.addConstant(Int(idx)))
			if err = c.Compile(m.Default); err != nil {
				return err
			}
			n++
		}
		idx++
	}
	if n > 0 {
		c.emit(nd, OpInterfaceDefaults, n)
	}
	return nil
}

// ifaceTypeCaptures are the keys (TypeKey) and the symbols of the local and
// free variables the field types of iface — and of the interfaces they
// write — name; keys is nil when no field type names one, nor iface itself.
func (c *Compiler) ifaceTypeCaptures(iface *Interface) (keys Array, cells []*SymbolInfo) {
	self := false
	seen := map[int64]bool{}
	walked := map[*Interface]bool{}
	var walk func(i *Interface)
	field := func(f *InterfaceField) {
		for _, s := range f.TypesSymbols {
			switch s.Scope {
			case ScopeLocal, ScopeFree, ScopeGlobal:
				if s.Name == iface.IName {
					self = true
				} else if s.Scope != ScopeGlobal && !seen[TypeKey(s)] {
					seen[TypeKey(s)] = true
					cells = append(cells, s)
				}
			case ScopeConstant:
				switch nested := c.constants[s.Index].(type) {
				case *Interface:
					walk(nested)
				case *ArrayType, *PtrType:
					// `items []Item`: the variables its element types name
					_, elemCells := structuralCells(nested)
					for _, es := range elemCells {
						if es.Name == iface.IName {
							continue
						}
						if !seen[TypeKey(es)] {
							seen[TypeKey(es)] = true
							cells = append(cells, es)
						}
					}
				}
			}
		}
	}
	walk = func(i *Interface) {
		if walked[i] {
			return
		}
		walked[i] = true
		for _, f := range i.Fields {
			field(f)
		}
		if i.Elem != nil {
			field(i.Elem)
		}
	}
	walk(iface)
	if !self && len(cells) == 0 {
		return nil, nil
	}
	keys = make(Array, len(cells))
	for i, s := range cells {
		keys[i] = Int(TypeKey(s))
	}
	return keys, cells
}

func (c *Compiler) compileInterfaceStmt(nd *node.InterfaceStmt) error {
	// an anonymous `interface { … }` statement is just an expression statement
	if nd.NameExpr == nil {
		return c.compileInterfaceExpr(&nd.InterfaceExpr)
	}
	name, _ := nd.NameExpr.(*node.IdentExpr)
	if name == nil {
		return c.Errorf(nd, "require NameExpr as *Ident")
	}
	// `interface Name { … }` -> `const Name = <the interface constant>`
	return c.Compile(&node.DeclStmt{
		Decl: &node.GenDecl{
			Tok: token.Const,
			Specs: []node.Spec{
				&node.ValueSpec{
					Idents: []*node.IdentExpr{name},
					Values: []node.Expr{&nd.InterfaceExpr},
				},
			},
		},
	})
}

// compileFuncHeaderExpr compiles a `<(params) <return>>` header value to a
// *FuncHeaderObject bytecode constant. Each parameter/return type is stored as a
// compile-time symbol (via nameSymbolsOfTypedIdent, the same mechanism used for
// a CompiledFunction's param types) and resolved to its ObjectType per-VM at run
// time, so the constant is immutable and thread-safe. The header is tagged with
// the current module (c.module) for its module-qualified FullName.
func (c *Compiler) compileFuncHeaderExpr(nd *node.FuncHeaderExpr) error {
	h, err := c.buildFuncHeaderObject(nd)
	if err != nil {
		return err
	}
	c.emit(nd, OpConstant, c.addConstant(h))
	return nil
}

// compileArrayTypeExpr compiles an array type (`[]int`, `[]<int|str>`) written as
// a VALUE — a class field's type, say, which the compiler emits as an argument
// to the `typedIdent` builtin. It is the same constant the type position builds
// (structuralTypeSymbol), pushed on the stack.
func (c *Compiler) compileArrayTypeExpr(nd *node.ArrayTypeExpr) error {
	return c.compileStructuralTypeExpr(nd)
}

// compileStructuralTypeExpr pushes the constant a structural type written as a
// value compiles to (see compileArrayTypeExpr): an array or a pointer type.
func (c *Compiler) compileStructuralTypeExpr(nd node.Expr) error {
	sym, err := c.structuralTypeSymbol(nd)
	if err != nil {
		return err
	}
	if sym.Scope == ScopeBuiltin { // `type []any`: the builtin array
		c.emit(nd, OpGetBuiltin, sym.Index)
		return nil
	}
	// element types naming a variable of this frame: TypeCells(<type>,
	// keys, cell…) binds them where it is written (objects_type_cells.go)
	keys, cells := structuralCells(c.constants[sym.Index])
	if keys == nil {
		c.emit(nd, OpConstant, sym.Index)
		return nil
	}
	c.emit(nd, OpGetBuiltin, int(BuiltinTypeCells))
	c.emit(nd, OpConstant, sym.Index)
	c.emit(nd, OpConstant, c.addConstant(keys))
	for _, s := range cells {
		if s.Scope == ScopeLocal {
			c.emit(nd, OpGetLocalPtr, s.Index)
		} else {
			c.emit(nd, OpGetFreePtr, s.Index)
		}
	}
	c.emit(nd, OpCall, 2+len(cells), 0)
	return nil
}

// compileTypeUnionExpr compiles a `type <T1|T2|…>` value: each member type is
// compiled to the value it names (a named type resolves to its ObjectType; an
// `interface`/`meti` literal to its structural value), then OpMakeTypeUnion pops
// them and builds a *TypeUnion at run time.
//
// A member `*X` — one target, not enveloped — may spread an array of types
// into the union (`type <A | *arr | B>`): it compiles to TypeUnionSpread(X,
// *X), which is X's types when X is an array at run time, else the pointer
// type *X, as written anywhere else.
func (c *Compiler) compileTypeUnionExpr(nd *node.TypeUnionExpr) error {
	for _, t := range nd.Types {
		if target := typeUnionSpreadTarget(t.Expr); target != nil {
			c.emit(t, OpGetBuiltin, int(BuiltinTypeUnionSpread))
			if err := c.Compile(target); err != nil {
				return err
			}
			if err := c.Compile(t.Expr); err != nil {
				return err
			}
			c.emit(t, OpCall, 2, 0)
			continue
		}
		if err := c.Compile(t.Expr); err != nil {
			return err
		}
	}
	// a declared union's metadata (`[m] type T <A|B>`): on the top of its
	// types, taken by OpMakeTypeUnionMeta
	if nd.Meta != nil && len(nd.Meta.Elements) > 0 {
		if err := c.Compile(nd.Meta); err != nil {
			return err
		}
		c.emit(nd, OpMakeTypeUnionMeta, len(nd.Types))
		return nil
	}
	c.emit(nd, OpMakeTypeUnion, len(nd.Types))
	return nil
}

// typeUnionSpreadTarget is X of a union member `*X` that may spread an array
// (compileTypeUnionExpr): one target, not enveloped, a name or a selector or
// an index of one — a value an array may be in; nil for any other member
// (`*<A|B>`, `*[]int`, a plain type).
func typeUnionSpreadTarget(e node.Expr) node.Expr {
	pt, ok := e.(*node.PtrTypeExpr)
	if !ok || pt.Enveloped || len(pt.Types) != 1 {
		return nil
	}
	switch x := pt.Types[0].Expr.(type) {
	case *node.IdentExpr, *node.SelectorExpr, *node.IndexExpr:
		return x
	}
	return nil
}

// buildFuncHeaderObject compiles a func-header AST node into a *FuncHeaderObject,
// with param/return types stored as compile-time symbols. Shared by
// compileFuncHeaderExpr and the `meti` compiler (whose headers are these
// objects). Anonymous headers get an incremented `fh#N` name.
func (c *Compiler) buildFuncHeaderObject(nd *node.FuncHeaderExpr) (*FuncHeaderObject, error) {
	// in an interface's `**Expr`, a header may name the interface `@self`
	if c.ifaceSpread > 0 {
		fh, _, err := c.buildCtxFuncHeaderObject(nd)
		return fh, err
	}
	defer c.withTypeParams(nd.TypeParams)()
	build := func(idents ...*node.TypedIdentExpr) (Array, error) {
		out := make(Array, 0, len(idents))
		for _, ti := range idents {
			if ti == nil {
				continue
			}
			name, symbols, err := c.paramSymbolsOfTypedIdent(nd, ti)
			if err != nil {
				return nil, err
			}
			out = append(out, &TypedIdent{Name: name, TypesSymbols: symbols})
		}
		return out, nil
	}

	params, err := build(nd.Params.Args.Values...)
	if err != nil {
		return nil, err
	}
	if nd.Params.Args.Var != nil {
		v, err := build(nd.Params.Args.Var)
		if err != nil {
			return nil, err
		}
		params = append(params, v...)
	}
	named, err := build(nd.Params.NamedArgs.Names...)
	if err != nil {
		return nil, err
	}
	ret, err := build(nd.Return...)
	if err != nil {
		return nil, err
	}

	name := nd.Name()
	if name == "" {
		name = c.newFuncHeaderName()
	}

	return &FuncHeaderObject{
		FuncName:    name,
		Params:      params,
		NamedParams: named,
		Return:      ret,
		Module:      c.module,
	}, nil
}

// absentPath flattens a selector/index chain (`a.b[c].d`) into its root
// expression and the ordered list of keys. Only selector and index links are
// accepted, since the absent-coalescing operators walk keys by membership.
func absentPath(lhs node.Expr) (root node.Expr, keys []node.Expr, ok bool) {
	var rev []node.Expr
	cur := lhs
	for {
		switch e := cur.(type) {
		case *node.SelectorExpr:
			rev = append(rev, e.Sel)
			cur = e.X
		case *node.IndexExpr:
			rev = append(rev, e.Index)
			cur = e.X
		default:
			if len(rev) == 0 {
				return nil, nil, false
			}
			keys = make([]node.Expr, len(rev))
			for i := range rev {
				keys[i] = rev[len(rev)-1-i]
			}
			return cur, keys, true
		}
	}
}

const absentTmp = "$absent$r"

// compileAbsent compiles `root.k0.k1…kn !? default` (absent coalescing): the
// value at the end of the path when every key along it is present (a key
// present with a nil value still counts), otherwise the default. The root is
// evaluated once and the default lazily. Lowered to a block expression:
//
//	{ $r := root; if k0 in $r { $r = $r[k0]; … if kn in $r { return $r[kn] } }; return default }
func (c *Compiler) compileAbsent(nd *node.BinaryExpr) error {
	root, keys, ok := absentPath(nd.LHS)
	if !ok {
		return c.Errorf(nd, "operator '!?' requires a selector or index on the left (e.g. a.b !? x or a[k] !? x)")
	}
	pos := nd.TokenPos
	r := func() *node.IdentExpr { return node.EIdent(absentTmp, pos) }

	// Innermost: if last key present, return $r[lastKey].
	last := len(keys) - 1
	inner := node.Stmt(&node.IfStmt{
		IfPos: pos,
		Cond:  node.EBinary(keys[last], r(), token.In, pos),
		Body:  node.SBlock(pos, pos, node.SReturn(pos, node.EIndex(r(), keys[last], pos, pos))),
	})
	// Wrap intermediates from the inside out: if ki present, descend and continue.
	for i := last - 1; i >= 0; i-- {
		inner = &node.IfStmt{
			IfPos: pos,
			Cond:  node.EBinary(keys[i], r(), token.In, pos),
			Body: node.SBlock(pos, pos,
				node.SAssign([]node.Expr{r()}, []node.Expr{node.EIndex(r(), keys[i], pos, pos)}, token.Assign, pos),
				inner,
			),
		}
	}
	stmts := node.Stmts{
		node.SAssign([]node.Expr{r()}, []node.Expr{root}, token.Define, pos),
		inner,
		node.SReturn(pos, nd.RHS),
	}
	// Immediately-invoked function: evaluates the root once, walks the path and
	// returns the leaf, or the default on the fall-through (default stays lazy).
	fn := &node.FuncExpr{
		Type: &node.FuncType{FuncPos: pos},
		Body: node.SBlock(pos, pos, stmts...),
	}
	return c.Compile(&node.CallExpr{Func: fn, CallArgs: node.CallArgs{LParen: pos, RParen: pos}})
}

// compileAbsentAssign compiles `root.k0.k1…kn !?= value` (absent-coalescing
// assignment). Missing intermediate containers are auto-created as empty dicts,
// and the leaf is set only when absent; the value is evaluated lazily. Lowered
// to a scoped block:
//
//	{ $r := root; if !(k0 in $r) { $r[k0] = {} }; $r = $r[k0]; … if !(kn in $r) { $r[kn] = value } }
func (c *Compiler) compileAbsentAssign(nd *node.AssignStmt) error {
	if len(nd.LHS) != 1 || len(nd.RHS) != 1 {
		return c.Errorf(nd, "operator '!?=' requires a single target and value")
	}
	root, keys, ok := absentPath(nd.LHS[0])
	if !ok {
		return c.Errorf(nd, "operator '!?=' requires a selector or index on the left (e.g. a.b !?= x or a[k] !?= x)")
	}
	pos := nd.TokenPos
	r := func() *node.IdentExpr { return node.EIdent(absentTmp, pos) }
	notIn := func(key node.Expr) node.Expr {
		return node.EUnary(node.EBinary(key, r(), token.In, pos), token.Not, pos)
	}

	stmts := node.Stmts{
		node.SAssign([]node.Expr{r()}, []node.Expr{root}, token.Define, pos),
	}
	// Intermediate keys: vivify an empty dict when absent, then descend.
	for i := 0; i < len(keys)-1; i++ {
		stmts = append(stmts,
			&node.IfStmt{
				IfPos: pos,
				Cond:  notIn(keys[i]),
				Body: node.SBlock(pos, pos, node.SAssign(
					[]node.Expr{node.EIndex(r(), keys[i], pos, pos)},
					[]node.Expr{node.EDict(pos, pos)},
					token.Assign, pos)),
			},
			node.SAssign([]node.Expr{r()}, []node.Expr{node.EIndex(r(), keys[i], pos, pos)}, token.Assign, pos),
		)
	}
	// Leaf: assign only when absent.
	last := len(keys) - 1
	stmts = append(stmts, &node.IfStmt{
		IfPos: pos,
		Cond:  notIn(keys[last]),
		Body: node.SBlock(pos, pos, node.SAssign(
			[]node.Expr{node.EIndex(r(), keys[last], pos, pos)},
			[]node.Expr{nd.RHS[0]},
			token.Assign, pos)),
	})

	block := node.SBlock(pos, pos, stmts...)
	block.Scoped = true
	return c.Compile(block)
}

func (c *Compiler) compileLogical(nd *node.BinaryExpr) error {
	// left side term
	if err := c.Compile(nd.LHS); err != nil {
		return err
	}

	// jump position
	var jumpPos int
	switch nd.Token {
	case token.LAnd:
		jumpPos = c.emit(nd, OpAndJump, 0)
	case token.Nullich:
		jumpPos = c.emit(nd, OpJumpNotNil, 0)
	case token.NoCoalesce:
		jumpPos = c.emit(nd, OpJumpNotNo, 0)
	default:
		jumpPos = c.emit(nd, OpOrJump, 0)
	}

	// right side term
	if err := c.Compile(nd.RHS); err != nil {
		return err
	}
	c.changeOperand(jumpPos, len(c.instructions))
	return nil
}

// asRangeExpr unwraps parentheses and returns the underlying `..` BinaryExpr,
// or nil when e is not a range expression.
func asRangeExpr(e node.Expr) *node.BinaryExpr {
	for {
		switch t := e.(type) {
		case *node.ParenExpr:
			e = t.Expr
		case *node.BinaryExpr:
			if t.Token == token.DotDot {
				return t
			}
			return nil
		default:
			return nil
		}
	}
}

// rangeCallExpr builds the `Range(from, to[; step=step])` call that a `..`
// expression compiles to.
func rangeCallExpr(from, to, step node.Expr) *node.CallExpr {
	call := &node.CallExpr{Func: &node.IdentExpr{Name: "Range"}}
	call.CallArgs.Args.Values = []node.Expr{from, to}
	if step != nil {
		call.CallArgs.NamedArgs.AppendS("step", step)
	}
	return call
}

// compileBroadcastExpr is `a .op b`: both operands, then OpBroadcast (the
// operator, with options); the call form's named arguments, a key-value
// array above the operands, are the options (`a.op(b; nested)`).
func (c *Compiler) compileBroadcastExpr(nd *node.BroadcastExpr) error {
	if !nd.Token.IsBroadcastOperator() {
		return c.Errorf(nd, "invalid broadcast operator: .%s", nd.Token.String())
	}
	if err := c.Compile(nd.LHS); err != nil {
		return err
	}
	if err := c.Compile(nd.RHS); err != nil {
		return err
	}
	withOptions := 0
	if nd.Args != nil && nd.Args.NamedArgs.Valid() {
		kva := namedArgsLit(&nd.Args.NamedArgs)
		if err := c.Compile(kva); err != nil {
			return err
		}
		withOptions = 1
	}
	c.emit(nd, OpBroadcast, int(nd.Token), withOptions)
	return nil
}

func (c *Compiler) compileBinaryExpr(nd *node.BinaryExpr) error {
	if nd.Token == token.TripleColon {
		return c.Errorf(nd, "`:::` was replaced: `:>` transforms into a class, an enum value, an interface, a dict or a key-value array; `::>` converts to any type")
	}
	// `from .. to` is sugar for `Range(from, to)`; `(from .. to) / step` (and the
	// equivalent `from .. to / step`) is `Range(from, to; step=step)`.
	if nd.Token == token.DotDot {
		return c.Compile(rangeCallExpr(nd.LHS, nd.RHS, nil))
	}
	if nd.Token == token.Quo {
		if rng := asRangeExpr(nd.LHS); rng != nil {
			return c.Compile(rangeCallExpr(rng.LHS, rng.RHS, nd.RHS))
		}
	}

	if nd.Token == token.Pipe {
		var call node.CallExpr
		switch t := nd.RHS.(type) {
		case *node.CallExpr:
			call = *t
		default:
			call = node.CallExpr{
				Func: t,
			}
		}
		call.CallArgs.Args.Values = append([]node.Expr{nd.LHS}, call.CallArgs.Args.Values...)
		return c.Compile(&call)
	}

	// `import("config/*")::dict` builds the dict of modules directly.
	if imp := c.globImportDictCast(nd); imp != nil {
		return c.compileImport(imp, true)
	}

	if err := c.Compile(nd.LHS); err != nil {
		return err
	}

	if err := c.Compile(nd.RHS); err != nil {
		return err
	}

	switch nd.Token {
	case token.DoubleColon:
		// `obj :: Type` yields obj when it is assignable to Type, else throws.
		c.emit(nd, OpAssign)
	case token.ColonGreater:
		// `obj :> Type` transforms into a class, an enum value, an interface, a
		// dict or a key-value array: a dict cast to an interface builds its
		// class/interface-typed fields and gathers `**name` rest keys; any other
		// target is `::>`.
		c.emit(nd, OpAssignTransformStrict)
	case token.DoubleColonGreater:
		// `obj ::> Type` converts: everything `:>` does, plus a builtin type's
		// constructor, a typed array's items, a transformer function.
		c.emit(nd, OpAssignTransform)
	case token.Equal:
		c.emit(nd, OpEqual)
	case token.NotEqual:
		c.emit(nd, OpNotEqual)
	case token.NotSame:
		// `a !== b` is `!(a === b)`.
		c.emit(nd, OpBinary, int(token.Same))
		c.emit(nd, OpUnary, int(token.Not))
	default:
		if !nd.Token.IsBinaryOperator() {
			return c.Errorf(nd, "invalid binary operator: %s",
				nd.Token.String())
		}
		c.emit(nd, OpBinary, int(nd.Token))
	}
	return nil
}

func (c *Compiler) compileUnaryExpr(nd *node.UnaryExpr) error {
	// prefix `++x` / `--x` mutate the operand and yield its new value
	if nd.Token == token.Inc || nd.Token == token.Dec {
		return c.compilePrefixIncDec(nd)
	}
	if isMain, _ := nd.Expr.(*node.IsMainLit); isMain != nil && nd.Token == token.Not {
		c.emit(nd, OpNotIsMain)
	} else if err := c.Compile(nd.Expr); err != nil {
		return err
	} else {
		switch nd.Token {
		case token.Not, token.Sub, token.Xor, token.Add:
			c.emit(nd, OpUnary, int(nd.Token))
		case token.Null:
			c.emit(nd, OpIsNil)
		case token.NotNull:
			c.emit(nd, OpNotIsNil)
		default:
			return c.Errorf(nd,
				"invalid unary operator: %s", nd.Token.String())
		}
	}
	return nil
}

// compilePrefixIncDec compiles `++ident` / `--ident`: apply the unary
// increment/decrement operator to the variable's current value, store the
// result back and leave the new value on the stack.
func (c *Compiler) compilePrefixIncDec(nd *node.UnaryExpr) error {
	ident, _ := nd.Expr.(*node.IdentExpr)
	if ident == nil {
		return c.Errorf(nd, "operator %q requires a variable operand", nd.Token.String())
	}
	// load current value, apply the operator
	if err := c.Compile(ident); err != nil {
		return err
	}
	c.emit(nd, OpUnary, int(nd.Token))
	// store the new value back into the variable (consumes it)
	if err := c.compileDefineAssign(nd, ident, token.Var, token.Assign, false); err != nil {
		return err
	}
	// yield the new value
	return c.Compile(ident)
}

func (c *Compiler) compileSelectorExpr(nd *node.SelectorExpr) error {
	defer c.pushSelector()()
	expr, selectors := resolveSelectorExprs(nd)

	// `env.NAME` reads the environment variable via the dedicated OpEnvGet
	// (push the key, then OpEnvGet). Deeper access (`env.parent.X`) falls back to
	// the generic OpEnv + OpGetIndex path below.
	if _, ok := expr.(*node.EnvLit); ok && len(selectors) == 1 {
		if err := c.Compile(selectors[0]); err != nil {
			return err
		}
		c.emit(nd, OpEnvGet)
		return nil
	}

	// Builtin module member access: `module.NAME`, where `module` is a builtin
	// module namespace and `module.NAME` is a registered qualified builtin,
	// compiles to a single OpGetBuiltin instead of loading the namespace dict
	// and indexing it. A shadowing local/global `module` disables this.
	if ident, ok := expr.(*node.IdentExpr); ok && len(selectors) == 1 {
		if sel, _ := selectors[0].(*node.StrLit); sel != nil {
			if base, ok := c.symbolTable.Resolve(ident.Name); ok && base.Scope == ScopeBuiltin {
				if sym, ok := c.symbolTable.Resolve(ident.Name + "." + sel.Value()); ok &&
					sym.Scope == ScopeBuiltin {
					c.emit(nd, OpGetBuiltin, sym.Index)
					return nil
				}
			}
		}
	}

	if err := c.Compile(expr); err != nil {
		return err
	}
	for _, selector := range selectors {
		if err := c.Compile(selector); err != nil {
			return err
		}
	}
	c.emit(nd, OpGetIndex, len(selectors))
	return nil
}

// isSelectorNode reports whether n is a selector expression (plain or nullish).
func isSelectorNode(n ast.Node) bool {
	switch n.(type) {
	case *node.SelectorExpr, *node.NullishSelectorExpr:
		return true
	default:
		return false
	}
}

func (c *Compiler) pushSelector() func() {
	var (
		increases bool
		stackLen  = len(c.stack)
	)
	// A selector whose parent (c.stack[stackLen-2]) is itself a selector belongs
	// to the same selector group; otherwise it starts a new one. When the parent
	// is absent (a selector compiled at stack depth < 2, e.g. as a directly
	// compiled call argument), start a new group rather than underflowing.
	switch {
	case stackLen >= 2 && isSelectorNode(c.stack[stackLen-2]):
	default:
		increases = true
		c.selectorStack = append(c.selectorStack, nil)
	}
	i := len(c.selectorStack) - 1
	j := len(c.selectorStack[i])
	c.selectorStack[i] = append(c.selectorStack[i], nil)
	return func() {
		for _, f := range c.selectorStack[i][j] {
			f()
		}
		c.selectorStack[i] = c.selectorStack[i][:j]
		if increases {
			c.selectorStack = c.selectorStack[:i]
		}
	}
}

func (c *Compiler) selectorHandler(f func()) {
	l := len(c.selectorStack) - 1
	c.selectorStack[l][0] = append(c.selectorStack[l][0], f)
}

func (c *Compiler) compileNullishSelectorExpr(nd *node.NullishSelectorExpr) error {
	defer c.pushSelector()()

	expr, selectors := resolveSelectorExprs(nd)

	var jumpPos int

	if err := c.Compile(expr); err != nil {
		return err
	}

	// Index through the intermediate selectors first, so the value guarded by
	// `?.` is the operand immediately to its left. This matters when the base is
	// an index expression (e.g. `arr[0]?.v`): resolveSelectorExprs flattens the
	// `[0]` into the selector list, and without indexing it here the OpJumpNil
	// below would test the index key rather than the value of `arr[0]`.
	if n := len(selectors) - 1; n > 0 {
		for _, selector := range selectors[:n] {
			if err := c.Compile(selector); err != nil {
				return err
			}
		}
		c.emit(nd, OpGetIndex, n)
	}

	jumpPos = c.emit(nd, OpJumpNil, 0)
	c.selectorHandler(func() {
		c.changeOperand(jumpPos, len(c.instructions))
	})

	if err := c.Compile(selectors[len(selectors)-1]); err != nil {
		return err
	}
	c.emit(nd, OpGetIndex, 1)
	return nil
}

func resolveSelectorExprs(nd node.Expr) (expr node.Expr, selectors []node.Expr) {
	expr = nd
	switch v := nd.(type) {
	case *node.SelectorExpr:
		expr, selectors = resolveIndexExprs(v.X)
		selectors = append(selectors, v.Sel)
	case *node.NullishSelectorExpr:
		expr, selectors = resolveIndexExprs(v.Expr)
		selectors = append(selectors, v.Sel)
	}
	return
}

func (c *Compiler) compileIndexExpr(nd *node.IndexExpr) error {
	if usesIndexEnd(nd.Index) {
		return c.withIndexOwner(nd.X, func() error {
			if err := c.Compile(nd.Index); err != nil {
				return err
			}
			c.emit(nd, OpGetIndex, 1)
			return nil
		})
	}
	expr, indexes := resolveIndexExprs(nd)
	// `x.name[A, B]`: one chain, so that an instance sees the name with what
	// indexes it — its generic method or property, bound (issue #23)
	if sel, ok := expr.(*node.SelectorExpr); ok && !c.isBuiltinModuleSelector(sel) {
		var selectors []node.Expr
		expr, selectors = resolveSelectorExprs(sel)
		indexes = append(selectors, indexes...)
	}
	if err := c.Compile(expr); err != nil {
		return err
	}
	for _, index := range indexes {
		if err := c.Compile(index); err != nil {
			return err
		}
	}
	c.emit(nd, OpGetIndex, len(indexes))
	return nil
}

// isBuiltinModuleSelector reports whether sel is `module.NAME` of a builtin
// module, compiled to its builtin (compileSelectorExpr).
func (c *Compiler) isBuiltinModuleSelector(sel *node.SelectorExpr) bool {
	ident, ok := sel.X.(*node.IdentExpr)
	if !ok {
		return false
	}
	base, ok := c.symbolTable.Resolve(ident.Name)
	return ok && base.Scope == ScopeBuiltin
}

func resolveIndexExprs(nd node.Expr) (expr node.Expr, indexes []node.Expr) {
	expr = nd
	// an index with `end` is not merged: what it is the last index of is
	// evaluated on its own (compileIndexExpr)
	if v, ok := nd.(*node.IndexExpr); ok && !usesIndexEnd(v.Index) {
		expr, indexes = resolveIndexExprs(v.X)
		indexes = append(indexes, v.Index)
	}
	return
}

func (c *Compiler) compileSliceExpr(nd *node.SliceExpr) error {
	if usesIndexEnd(nd.Low) || usesIndexEnd(nd.High) {
		return c.withIndexOwner(nd.Expr, func() error { return c.compileSliceBounds(nd) })
	}
	if err := c.Compile(nd.Expr); err != nil {
		return err
	}
	return c.compileSliceBounds(nd)
}

func (c *Compiler) compileSliceBounds(nd *node.SliceExpr) error {

	if nd.Low != nil {
		if err := c.Compile(nd.Low); err != nil {
			return err
		}
	} else {
		c.emit(nd, OpNil)
	}

	if nd.High != nil {
		if err := c.Compile(nd.High); err != nil {
			return err
		}
	} else {
		c.emit(nd, OpNil)
	}

	c.emit(nd, OpSliceIndex)
	return nil
}

// usesIndexEnd reports whether e holds an `end` of the brackets it is in: not
// one of other brackets inside it (`b[end]` in `a[b[end]]`), whose X may.
func usesIndexEnd(e node.Expr) (found bool) {
	if e == nil {
		return false
	}
	node.Walk(e, func(n ast.Node) bool {
		if found {
			return false
		}
		switch t := n.(type) {
		case *node.IndexEndExpr:
			found = true
		case *node.IndexExpr:
			found = usesIndexEnd(t.X)
			return false
		case *node.SliceExpr:
			found = usesIndexEnd(t.Expr)
			return false
		}
		return true
	})
	return
}

// withIndexOwner compiles x once into a hidden local, left on the stack, and
// then f, where `end` is the last index of it.
func (c *Compiler) withIndexOwner(x node.Expr, f func() error) error {
	c.symbolTable = c.symbolTable.Fork(true)
	defer func() { c.symbolTable = c.symbolTable.Parent(false) }()
	if err := c.Compile(x); err != nil {
		return err
	}
	name := fmt.Sprintf(":end%d", len(c.indexOwners))
	sym, _ := c.symbolTable.DefineLocal(name)
	c.emit(x, OpDefineLocal, sym.Index)
	c.emit(x, OpGetLocal, sym.Index)
	return c.withOwner(&node.IdentExpr{Name: name, NamePos: x.Pos()}, f)
}

// withOwner compiles f with `end` the last index of owner.
func (c *Compiler) withOwner(owner node.Expr, f func() error) error {
	c.indexOwners = append(c.indexOwners, owner)
	defer func() { c.indexOwners = c.indexOwners[:len(c.indexOwners)-1] }()
	return f()
}

// compileIndexEnd compiles `end`: `len(owner) - 1`.
func (c *Compiler) compileIndexEnd(nd *node.IndexEndExpr) error {
	if len(c.indexOwners) == 0 {
		return c.Errorf(nd, "`end` outside the brackets of an index")
	}
	c.emit(nd, OpGetBuiltin, int(BuiltinLen))
	if err := c.Compile(c.indexOwners[len(c.indexOwners)-1]); err != nil {
		return err
	}
	c.emit(nd, OpCall, 1, 0)
	c.emit(nd, OpConstant, c.addConstant(Int(1)))
	c.emit(nd, OpBinary, int(token.Sub))
	return nil
}

func (c *Compiler) compileCallExpr(nd *node.CallExpr) error {
	if done, err := c.compileUUIDConstant(nd); done || err != nil {
		return err
	}
	var (
		selExpr    *node.SelectorExpr
		isSelector bool
		op         = OpCall
	)

	if nd.Func != nil {
		selExpr, isSelector = nd.Func.(*node.SelectorExpr)
	}
	if isSelector {
		if err := c.Compile(selExpr.X); err != nil {
			return err
		}
		op = OpCallName
	} else {
		if err := c.Compile(nd.Func); err != nil {
			return err
		}
	}

	return c.compileCallArgs(nd.CallPos(), op, &nd.CallArgs, selExpr)
}

// compileUUIDConstant compiles `uuid("…")` — the builtin uuid (no name that
// shadows it, nor one an application set in its place: Builtins.Set gives
// that another index) called with a text literal alone — as the UUID
// constant: read once, when the code compiles, never again as it runs. A text
// that is no UUID stays the call it is written as — its error the run's, as
// ever (a `try` catches it) —; so does any other call of uuid: no argument, a
// value not literal, bytes. It reports whether it compiled nd.
func (c *Compiler) compileUUIDConstant(nd *node.CallExpr) (bool, error) {
	id, ok := nd.Func.(*node.IdentExpr)
	if !ok || id.Name != "uuid" {
		return false, nil
	}
	args := &nd.CallArgs
	if len(args.Args.Values) != 1 || args.Args.Var != nil || len(args.NamedArgs.Names) != 0 {
		return false, nil
	}
	text, ok := textLiteral(args.Args.Values[0])
	if !ok {
		return false, nil
	}
	if sym, ok := c.symbolTable.Resolve(id.Name); !ok || sym.Scope != ScopeBuiltin || BuiltinType(sym.Index) != BuiltinUUID {
		return false, nil
	}
	u, err := ParseUUID(text)
	if err != nil {
		return false, nil
	}
	c.emit(nd, OpConstant, c.addConstant(u))
	return true, nil
}

// textLiteral is the text of a literal of one — "…", `…`, a heredoc —, and
// whether e is one (an interpolated one is not: its text is the run's).
func textLiteral(e node.Expr) (string, bool) {
	switch t := e.(type) {
	case *node.StrLit:
		return t.Value(), true
	case *node.RawStrLit:
		return t.Value(), true
	case *node.HeredocLit:
		return t.Value(), true
	case *node.RawHeredocLit:
		return t.Value(), true
	}
	return "", false
}

// compileNullishCallExpr compiles `x?.(args)`: evaluate x once, and call it only
// when it is not nil; otherwise the expression yields nil. OpJumpNil peeks the
// callee (without popping) so both branches leave exactly one value on the
// stack: the call result when non-nil, or nil when the guard short-circuits.
func (c *Compiler) compileNullishCallExpr(nd *node.NullishCallExpr) error {
	if err := c.Compile(nd.Func); err != nil {
		return err
	}
	jumpPos := c.emit(nd, OpJumpNil, 0)
	if err := c.compileCallArgs(nd.CallPos(), OpCall, &nd.CallArgs, nil); err != nil {
		return err
	}
	c.changeOperand(jumpPos, len(c.instructions))
	return nil
}

func (c *Compiler) compileCallArgs(pos source.Pos, op Opcode, nd *node.CallArgs, selExpr *node.SelectorExpr) error {
	var (
		flags   OpCallFlag
		numArgs int
	)

	// Interleaved / multiple positional spreads (`f(1, *a, 2, *b)`) are kept
	// inline in Values by ToCallArgs. Merge them into a single array (reusing the
	// array-literal spread lowering) and pass it as the sole var-arg.
	var inlineSpread bool
	for _, arg := range nd.Args.Values {
		if _, ok := arg.(*node.ArgVarLit); ok {
			inlineSpread = true
			break
		}
	}

	if inlineSpread {
		if err := c.compileArrayLit(&node.ArrayExpr{Elements: nd.Args.Values}); err != nil {
			return err
		}
		numArgs = 1
		flags |= OpCallFlagVarArgs
	} else {
		numArgs = len(nd.Args.Values)
		for _, arg := range nd.Args.Values {
			if err := c.Compile(arg); err != nil {
				return err
			}
		}
		if nd.Args.Var != nil {
			numArgs++
			flags |= OpCallFlagVarArgs
			if err := c.Compile(nd.Args.Var.Value); err != nil {
				return err
			}
		}
	}

	if numKwargs := len(nd.NamedArgs.Names); numKwargs > 0 {
		flags |= OpCallFlagNamedArgs
		if err := c.compileKeyValueArrayLit(namedArgsLit(&nd.NamedArgs)); err != nil {
			return err
		}
	}

	if selExpr != nil {
		if err := c.Compile(selExpr.Sel); err != nil {
			return err
		}
	}

	c.emitPos(pos, nd, op, numArgs, int(flags))
	return nil
}

// namedArgsLit is the key-value array of the named arguments of a call (a
// flag is yes; `**kva` spreads).
func namedArgsLit(named *node.CallExprNamedArgs) *node.KeyValueArrayLit {
	kva := &node.KeyValueArrayLit{Elements: make([]node.Expr, len(named.Names))}
	for i, name := range named.Names {
		value := named.Values[i]
		if name.Var {
			kva.Elements[i] = &node.NamedArgVarLit{Value: name.Exp}
			continue
		}
		if value == nil {
			// is flag
			value = &node.FlagLit{Value: true}
		}
		if name.Exp != nil {
			kva.Elements[i] = &node.KeyValueLit{Key: name.Expr(), Value: value}
		} else {
			kva.Elements[i] = &node.KeyValuePairLit{Key: name.Expr(), Value: value}
		}
	}
	return kva
}

func (c *Compiler) compileFile(nd *parser.File) (err error) {
	return c.compileFileStmts(nd.Stmts)
}

func (c *Compiler) compileFileStmts(stmts node.Stmts) (err error) {
	var paramsNames []string
	// the output of the program recorded for its output checks
	if c.opts.Checks && hasOutputCheck(stmts) {
		if err = c.emitCheckCall(nil, checkStartFunc); err != nil {
			return
		}
	}

	for _, stmt := range stmts {
		switch stmt := stmt.(type) {
		case *node.DeclStmt:
			if g, _ := stmt.Decl.(*node.GenDecl); g != nil {
				if g.Tok == token.Param {
					// puts exports dict after param decl
					positional, named := g.Params()
					for _, spec := range positional {
						paramsNames = append(paramsNames, spec.Ident.Ident.Name)
					}
					for _, spec := range named {
						paramsNames = append(paramsNames, spec.Ident.Ident.Name)
					}
					break
				}
			}
		}
	}

	if len(paramsNames) > 0 {
		if _, err = c.symbolTable.defineParamsVar(paramsNames); err != nil {
			return
		}
	}

	// A non-main module's exports are collected (compileExportStmt accumulates)
	// and lowered together as a single dict + OpExtendModule, emitted right after
	// the last export statement so it precedes any trailing statement (e.g. an
	// explicit `return`) instead of becoming dead code at the end. The main module
	// ignores exports entirely, so no split is needed there.
	lastExport := -1
	if c.module == nil || !c.module.IsMain() {
		for i, stmt := range stmts {
			if _, ok := stmt.(*node.ExportStmt); ok {
				lastExport = i
			}
		}
	}
	if lastExport < 0 {
		return c.compileStmts(stmts...)
	}
	if err := c.expandNew(stmts); err != nil {
		return err
	}
	// one list — its consts visible in the whole file —, the exports flushed
	// after the last one
	return c.hoisted(stmts, func() error {
		if err := c.compileStmtList(stmts[:lastExport+1]...); err != nil {
			return err
		}
		if err := c.flushExports(stmts[lastExport]); err != nil {
			return err
		}
		return c.compileStmtList(stmts[lastExport+1:]...)
	})
}

func (c *Compiler) defineModule(module *ModuleSpec) *storeItem {
	return c.addModule(1, module)
}

func (c *Compiler) CompileModule(nd *ModuleStmt) (err error) {
	c.defineModule(nd.Module)
	c.module = nd.Module
	return c.compileFileStmts(nd.Stmts)
}

// compileIncludeStmt lowers an `include` statement. Unlike `import` (which loads
// a module and passes params), `include` compiles each named source file inline
// into the current scope: the file's statements are emitted directly, wrapped in
// OpPushSource/OpPopSource so `@file`/`@files` report the included
// source while its code runs. Includes may nest; a cycle is reported.
func (c *Compiler) compileIncludeStmt(nd *node.IncludeStmt) (err error) {
	// include takes no module params, so its filters need no `@` prefix.
	filters, rest, err := c.globFilterArgs(nd, "include", "", &nd.NamedArgs)
	if err != nil {
		return err
	}
	if rest.Valid() {
		return c.Errorf(nd, "include: unexpected named arg %q (only includes, excludes, includes_re and excludes_re)",
			rest.Names[0].String())
	}

	hasGlob := false
	for _, pth := range nd.Paths {
		path := pth.Value()
		if path == "" {
			return c.Errorf(pth, "include: empty path")
		}
		if !IsGlobPattern(path) {
			if err = c.includeFile(pth, path); err != nil {
				return err
			}
			continue
		}
		// `include ("parts/*.gad")` — every matching file, sorted by path.
		hasGlob = true
		matches, err := c.globMatches(pth, "include", path, filters)
		if err != nil {
			return err
		}
		for _, m := range matches {
			if err = c.includeFile(pth, m.Name); err != nil {
				return err
			}
		}
	}
	if !hasGlob && !filters.IsZero() {
		return c.Errorf(nd, "include: the includes/excludes filters need a glob path")
	}
	return nil
}

// includeFile compiles one included file inline (see compileIncludeStmt).
func (c *Compiler) includeFile(pth *node.StrLit, path string) error {
	src, url, kind, rerr := c.resolveIncludeSource(pth, path)
	if rerr != nil {
		return rerr
	}

	if c.includeActive == nil {
		c.includeActive = map[string]bool{}
	}
	if c.includeActive[url] {
		return c.Errorf(pth, "include cycle detected: %q", url)
	}

	file, perr := c.parseIncludeFile(url, src, kind)
	if perr != nil {
		return c.error(pth, perr)
	}

	c.emit(pth, OpPushSource, c.addConstant(Str(url)))
	c.includeActive[url] = true
	cerr := c.compileStmts(file.Stmts...)
	delete(c.includeActive, url)
	if cerr != nil {
		return cerr
	}
	c.emit(pth, OpPopSource)
	return nil
}

// globFilterArgs splits the glob filter args out of named (see
// PathFiltersFromArgs), reporting a non-literal value or an invalid regexp as a
// compile error.
func (c *Compiler) globFilterArgs(nd ast.Node, what, prefix string, named *node.CallExprNamedArgs) (PathFilters, node.CallExprNamedArgs, error) {
	f, rest, bad := PathFiltersFromArgs(prefix, named)
	if bad != "" {
		return f, rest, c.Errorf(nd, "%s: %s must be a string literal or an array of them", what, bad)
	}
	if err := f.ValidateRe(); err != nil {
		return f, rest, c.Errorf(nd, "%s: invalid filter: %v", what, err)
	}
	return f, rest, nil
}

// globMatches expands a glob import/include pattern through the module map's
// ext importer (it must implement GlobExtImporter), sorted by path and narrowed
// by the filters (test files are skipped unless an include names them, see
// PathFilters.MatchModule). The importing module's own file and any file being
// included right now are skipped, so `import("./*.gad")` never imports itself.
func (c *Compiler) globMatches(nd ast.Node, what, pattern string, f PathFilters) ([]GlobMatch, error) {
	importer := c.moduleMap.Get(pattern)
	g, ok := importer.(GlobExtImporter)
	if !ok {
		return nil, c.Errorf(nd, "%s: glob pattern %q needs a file importer", what, pattern)
	}
	all, err := g.Glob()
	if err != nil {
		return nil, c.Errorf(nd, "%s: %q: %v", what, pattern, err)
	}
	self := c.selfSourcePaths()
	out := make([]GlobMatch, 0, len(all))
	for _, m := range all {
		if !f.MatchModule(m.Rel) || self[absPath(m.Name)] {
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

// selfSourcePaths are the absolute paths a glob must not match: the module
// being compiled and the files currently being included.
func (c *Compiler) selfSourcePaths() map[string]bool {
	self := map[string]bool{}
	add := func(name string) {
		name = strings.TrimPrefix(name, "file:")
		if name != "" {
			self[absPath(name)] = true
		}
	}
	if c.module != nil {
		add(c.module.Name)
		add(c.module.URL)
	}
	if c.file != nil {
		add(c.file.Name)
	}
	// The entry file when the main module is compiled under a synthetic name.
	add(c.opts.ModuleFile)
	for url := range c.includeActive {
		add(url)
	}
	return self
}

// absPath is filepath.Abs, or p itself when it cannot be made absolute.
func absPath(p string) string {
	if a, err := filepath.Abs(filepath.FromSlash(p)); err == nil {
		return a
	}
	return p
}

// resolveIncludeSource resolves an include path to its source bytes, canonical
// URL and dialect, using the same module map / importer machinery as `import`
// (so a registered source module or a file resolved by the ext importer both
// work).
func (c *Compiler) resolveIncludeSource(nd ast.Node, path string) (src []byte, url string, kind SourceKind, err error) {
	importer := c.moduleMap.Get(path)
	if importer == nil {
		err = c.Errorf(nd, "include: '%s' not found", path)
		return
	}

	name := path
	if ext, ok := importer.(ExtImporter); ok {
		var n string
		if n, err = ext.Name(); err != nil {
			err = c.Errorf(nd, "include: resolve name of '%s': %v", path, err.Error())
			return
		} else if n != "" {
			name = n
		}
	}

	spec := &ModuleSpec{ModuleInfo: ModuleInfo{Name: name}}
	mod, uri, ierr := importer.Import(c.opts.Context, spec)
	if ierr != nil {
		err = c.error(nd, ierr)
		return
	}

	switch v := mod.(type) {
	case SourceCode:
		src, kind = v.Data, v.Kind
	case []byte:
		src, kind = v, SourceKindGad
	default:
		err = c.Errorf(nd, "include: '%s' is not source code (%T)", path, v)
		return
	}

	url = uri
	if url == "" {
		url = name
	}
	return
}

// parseIncludeFile parses an included file's source into a Gad *parser.File,
// selecting the front-end by dialect (plain Gad / .gadt template / .gadx). The
// file is added to the shared FileSet so the inlined statements keep source
// positions pointing at the included file.
func (c *Compiler) parseIncludeFile(url string, src []byte, kind SourceKind) (*parser.File, error) {
	modFile := c.file.Set().AddFileData(url, -1, src)

	var trace io.Writer
	if c.opts.TraceParser {
		trace = c.trace
	}

	return parseSourceFile(modFile, kind, trace)
}

func (c *Compiler) compileImportExpr(nd *node.ImportExpr) (err error) {
	return c.compileImport(nd, false)
}

// compileImport compiles an import; asDict (a glob import cast `::dict`) builds
// a dict of the matched modules instead of an array (see compileGlobImport).
func (c *Compiler) compileImport(nd *node.ImportExpr, asDict bool) (err error) {
	moduleName, args := nd.Build()
	if moduleName == "" {
		return c.Errorf(nd, "empty module name")
	}

	filters, named, err := c.globFilterArgs(nd, "import", "@", &args.NamedArgs)
	if err != nil {
		return err
	}
	args.NamedArgs = named

	if IsGlobPattern(moduleName) {
		return c.compileGlobImport(nd, moduleName, filters, args, asDict)
	}
	if !filters.IsZero() {
		return c.Errorf(nd, "import: the @includes/@excludes filters need a glob pattern (got %q)", moduleName)
	}
	return c.compileImportModule(nd, moduleName, args)
}

// compileGlobImport compiles `import("dir/*.gad"; …)`: every module the glob
// pattern matches (sorted by path, narrowed by the @includes/@excludes
// filters) is imported with the same module args, and the expression yields an
// array of the imported modules, in that order.
//
// With asDict — the import cast to a dict, `import("config/*")::dict` — it
// yields a dict instead, built directly (no array to convert): each module
// keyed by its name, the matched path below the pattern's static directory
// without the source extension (`db_config`, `sub/cache_config`).
func (c *Compiler) compileGlobImport(nd *node.ImportExpr, pattern string, filters PathFilters, args node.CallArgs, asDict bool) error {
	matches, err := c.globMatches(nd, "import", pattern, filters)
	if err != nil {
		return err
	}
	for _, m := range matches {
		if asDict {
			key, _, _ := SourceStem(m.Rel, SourceExtensions) // the rel path when not a source
			c.emit(nd, OpConstant, c.addConstant(Str(key)))
		}
		if err = c.compileImportModule(nd, m.Name, args); err != nil {
			return err
		}
	}
	if asDict {
		c.emit(nd, OpDict, len(matches)*2)
	} else {
		c.emit(nd, OpArray, len(matches))
	}
	return nil
}

// globImportDictCast reports whether nd is `import(glob…) :: dict` (or `:>`, `::>`),
// returning the import: such a cast compiles straight to a dict of the modules.
func (c *Compiler) globImportDictCast(nd *node.BinaryExpr) *node.ImportExpr {
	if nd.Token != token.DoubleColon && nd.Token != token.ColonGreater && nd.Token != token.DoubleColonGreater {
		return nil
	}
	lhs := nd.LHS
	for {
		p, ok := lhs.(*node.ParenExpr)
		if !ok {
			break
		}
		lhs = p.Expr
	}
	imp, ok := lhs.(*node.ImportExpr)
	if !ok {
		return nil
	}
	if name, _ := imp.Build(); !IsGlobPattern(name) {
		return nil
	}
	id, ok := nd.RHS.(*node.IdentExpr)
	if !ok || id.Name != "dict" {
		return nil
	}
	if sym, ok := c.symbolTable.Resolve(id.Name); !ok || sym.Scope != ScopeBuiltin {
		return nil // a local `dict` shadows the builtin type
	}
	return imp
}

// compileImportModule compiles the import of one module by name (a registered
// module or a name the ext importer resolves), leaving the module value on the
// stack.
func (c *Compiler) compileImportModule(nd *node.ImportExpr, moduleName string, args node.CallArgs) (err error) {
	var (
		p   = c
		pth []int
	)

	for p != nil {
		pth = append(pth, p.module.Index)
		p = p.parent
	}

	importer := c.moduleMap.Get(moduleName)
	if importer == nil {
		return c.Errorf(nd, "module '%s' not found", moduleName)
	}

	extImp, isExt := importer.(ExtImporter)
	if isExt {
		if name, err := extImp.Name(); err != nil {
			return c.Errorf(nd, "resolve name of module '%s': %v", moduleName, err.Error())
		} else if len(name) > 0 {
			moduleName = name
		}
	}

	if err = c.checkCyclicImports(nd, moduleName); err != nil {
		return
	}

	pth = pth[:len(pth)-1]
	slices.Reverse(pth)

	moduleStoreEntry, exists := c.getModule(moduleName)
	if !exists {
		spec := &ModuleSpec{
			ModuleInfo: ModuleInfo{
				Name: moduleName,
			},
			Path: pth,
		}
		mod, url, err := importer.Import(c.opts.Context, spec)
		if err != nil {
			return c.error(nd, err)
		}
		switch v := mod.(type) {
		case []byte, SourceCode:
			// A bare []byte is plain Gad (back-compat); a SourceCode carries its
			// own dialect (.gad / .gadt / .gadx) so the module is parsed with the
			// matching front-end.
			sc, ok := v.(SourceCode)
			if !ok {
				sc = SourceCode{Data: mod.([]byte), Kind: SourceKindGad}
			}

			var moduleMap *ModuleMap
			if isExt {
				moduleMap = c.moduleMap.Fork(moduleName)
			} else {
				moduleMap = c.BaseModuleMap()
			}

			spec.URL = url

			err = c.compileModule(nd, importer, spec, moduleMap, sc.Data, sc.Kind)
			if err != nil {
				return err
			}

			moduleStoreEntry = c.moduleStore.items[spec.Index]
		case ModuleInitFunc:
			spec.URL = url
			spec.InitGoFunc = v.Caller(spec)
			moduleStoreEntry = c.addModule(1, spec)
		case *Bytecode:
			// a module compiled on its own (encoder.BytecodeModule): linked,
			// not compiled again (compiler_link.go)
			spec.URL = url
			moduleStoreEntry = c.addModule(1, spec)
			if err = c.linkModule(nd, spec, v); err != nil {
				return err
			}
		case *LinkedModule:
			// a module compiled on its own with a Go init (issue #17): linked,
			// its declared imports imported with it
			spec.URL = url
			moduleStoreEntry = c.addModule(1, spec)
			if err = c.linkModule(nd, spec, v.Bytecode); err != nil {
				return err
			}
			if err = c.linkGoImports(nd, spec, v); err != nil {
				return err
			}
		case BuiltinCompileModuleFunc:
			var (
				st = NewSymbolTable(c.symbolTable.builtins).
					DisableBuiltin(c.symbolTable.DisabledBuiltins()...)
				fork = c.fork(c.file, c.moduleMap, st)
				bc   *Bytecode
			)

			spec.URL = url
			moduleStoreEntry = c.addModule(1, spec)
			fork.module = spec
			fork.file = nil

			if bc, err = v(&BuiltinCompileModuleContext{
				Node:     nd,
				Compiler: fork,
				FileSet:  c.file.Set(),
				Spec:     spec,
			}); err != nil {
				return c.error(nd, err)
			}

			c.constants = bc.Constants
			spec.InitCompiledFunc = bc.Main
		default:
			return c.Errorf(nd, "invalid import value type: %T", v)
		}
	}

	switch moduleStoreEntry.typ {
	case 1:
		// load module
		// if module is already stored, load from VM.modulesCache otherwise call compiled function
		// and store copy of result to VM.modulesCache.
		c.emit(nd, OpLoadModule, moduleStoreEntry.storeIndex)
		jumpPos := c.emit(nd, OpJumpFalsy, 0)

		if err := c.compileCallArgs(nd.CallPos(), OpInitModule, &args, nil); err != nil {
			return c.Errorf(nd, "invalid init module args: %v", err)
		}

		c.changeOperand(jumpPos, len(c.instructions))
	case 2:
		// load module
		// if module is already stored, load from VM.modulesCache otherwise copy object
		// and store it to VM.modulesCache.
		c.emit(nd, OpLoadModule, moduleStoreEntry.storeIndex)
		jumpPos := c.emit(nd, OpJumpFalsy, 0)
		c.changeOperand(jumpPos, len(c.instructions))
	default:
		return c.Errorf(nd, "invalid module type: %v", moduleStoreEntry.typ)
	}
	return nil
}

func (c *Compiler) compileEmbedExpr(nd *node.EmbedExpr) (err error) {
	pth := nd.Path()
	if pth == "" {
		return c.Errorf(nd, "empty path")
	}

	importer := c.embeddedMap.Get(pth)
	if importer == nil {
		return c.Errorf(nd, "path '%s' not found", pth)
	}

	var (
		name,
		absPath string
	)

	if extImp, _ := importer.(EmbeddedExtImporter); extImp != nil {
		var tempName string
		if tempName, absPath, err = extImp.Paths(); err == nil {
			name = tempName
		} else {
			// if not exists, try import using current name
			if !os.IsNotExist(err) {
				return c.Errorf(nd, "resolve name of embed '%s': %v", pth, err.Error())
			}
			err = nil
			name = pth
		}
	} else {
		name = pth
	}

	constantIndex, _, exists := c.getEmbed(name)
	if !exists {
		opts := &EmbeddedImportOptions{
			Sources:    nd.Sources(),
			Includes:   nd.Includes(),
			Excludes:   nd.Excludes(),
			IncludesRe: nd.IncludesRe(),
			ExcludesRe: nd.ExcludesRe(),
			Tree:       nd.Tree(),
		}

		if configFile := nd.ConfigFile(); configFile != "" {
			if err = c.applyEmbedConfig(importer, configFile, absPath, opts); err != nil {
				return c.error(nd, err)
			}
		}

		data, err := importer.Import(c.opts.Context, name, absPath, opts)
		if err != nil {
			return c.error(nd, err)
		}
		constantIndex = c.addEmbed(data)
	}

	c.emit(nd, OpConstant, constantIndex)
	return nil
}

type embedConfig struct {
	Sources    []string `yaml:"sources"`
	Includes   []string `yaml:"includes"`
	Excludes   []string `yaml:"excludes"`
	IncludesRe []string `yaml:"includes_re"`
	ExcludesRe []string `yaml:"excludes_re"`
	Tree       bool     `yaml:"tree"`
}

// EmbeddedConfigReader is an importer of embeds that reads the config file
// of an embed itself (its roots: gad-lang/gad#30) — configFile relative to
// the directory of absPath —, not from disk as it is.
type EmbeddedConfigReader interface {
	ReadEmbedConfig(configFile, absPath string) ([]byte, error)
}

func (c *Compiler) applyEmbedConfig(importer any, configFile, absPath string, opts *EmbeddedImportOptions) error {
	var data []byte
	if r, ok := importer.(EmbeddedConfigReader); ok {
		var err error
		if data, err = r.ReadEmbedConfig(configFile, absPath); err != nil {
			return err
		}
	} else {
		var pth string
		if filepath.IsAbs(configFile) {
			pth = configFile
		} else if absPath != "" && filepath.IsAbs(absPath) {
			pth = filepath.Join(filepath.Dir(absPath), configFile)
		} else {
			pth = configFile
		}
		var err error
		if data, err = os.ReadFile(pth); err != nil {
			return err
		}
	}

	var cfg embedConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return err
	}

	if len(opts.Sources) == 0 && len(cfg.Sources) > 0 {
		opts.Sources = cfg.Sources
	}
	if len(opts.Includes) == 0 && len(cfg.Includes) > 0 {
		opts.Includes = cfg.Includes
	}
	if len(opts.Excludes) == 0 && len(cfg.Excludes) > 0 {
		opts.Excludes = cfg.Excludes
	}
	if len(opts.IncludesRe) == 0 && len(cfg.IncludesRe) > 0 {
		opts.IncludesRe = cfg.IncludesRe
	}
	if len(opts.ExcludesRe) == 0 && len(cfg.ExcludesRe) > 0 {
		opts.ExcludesRe = cfg.ExcludesRe
	}
	if !opts.Tree && cfg.Tree {
		opts.Tree = cfg.Tree
	}

	return nil
}

func (c *Compiler) compileCondExpr(nd *node.CondExpr) error {
	if v, ok := nd.Cond.(node.BoolExpr); ok {
		if v.Bool() {
			return c.Compile(nd.True)
		}
		return c.Compile(nd.False)
	}

	// `x == nil ? a : b` as any condition (see compileIfStmt): `??`'s jumps
	// leave the value on the stack, and an operation around the conditional
	// took it (`1 + (x == nil ? 1 : x)` was 1 + x + x).
	if err := c.Compile(nd.Cond); err != nil {
		return err
	}

	// first jump placeholder
	jumpPos1 := c.emit(nd, OpJumpFalsy, 0)
	if err := c.Compile(nd.True); err != nil {
		return err
	}

	// second jump placeholder
	jumpPos2 := c.emit(nd, OpJump, 0)

	// update first jump offset
	curPos := len(c.instructions)
	c.changeOperand(jumpPos1, curPos)
	if err := c.Compile(nd.False); err != nil {
		return err
	}
	// update second jump offset
	curPos = len(c.instructions)
	c.changeOperand(jumpPos2, curPos)
	return nil
}

func (c *Compiler) compileInterpolatedStringLit(nd *node.InterpolatedStringLit) error {
	var (
		tmplValue string
		// Raw forms are verbatim: disable the `\{` / `\}` delimiter escape so a
		// backslash stays literal (e.g. `` #`C:\{name}` `` → `C:\` + interpolation).
		raw bool
	)
	switch t := nd.Value.(type) {
	case *node.StrLit:
		// Keep `\{` / `\}` escaped so they survive to the interpolation parser as
		// literal braces instead of being treated as delimiters.
		tmplValue = t.InterpolationTemplate()
	case *node.RawStrLit:
		tmplValue = t.Value()
		raw = true
	case *node.RawHeredocLit:
		// Parse the untrimmed body so interpolation positions map to source;
		// Build re-applies the heredoc indentation stripping.
		tmplValue = t.RawContent()
		raw = true
	case *node.HeredocLit:
		// Parse the untrimmed, un-escaped body so interpolation positions map to
		// source; Build re-applies indentation stripping and escape processing.
		tmplValue = t.RawContent()
	case *node.SymbolLit:
		tmplValue = t.Value()
	default:
		return c.Errorf(nd, "expected string for interpolated string literal")
	}

	file, err := parser.ParseInterpolatedStringMode(tmplValue, nd.StringValuePos(), raw)
	if err != nil {
		return c.Errorf(nd, "interpolated string parse error: %w", err)
	}

	expr, err := nd.Build(file.Stmts)
	if err != nil {
		return c.Errorf(nd, "interpolated string build error: %w", err)
	}

	return c.Compile(expr)
}

// compilePtr compiles the address-of operator `&expr`, yielding a `ptr`:
//
//   - `&x` for a local or a captured (free) variable promotes its slot to a
//     shared cell (the one closures capture) and wraps it (OpVarPtr), so writes
//     through `p.v` change the variable itself;
//   - `&x` for a `global` points to its entry in the globals object;
//   - `&a.b` / `&a[i]` evaluate `a` and the key once and point to that member of
//     any IndexGetter (OpAddrOfIndex, see AddrOf).
//
// A constant, a builtin, or any other expression has no address.
func (c *Compiler) compilePtr(nd *node.Ptr) error {
	switch x := nd.Expr.(type) {
	case *node.IdentExpr:
		symbol, ok := c.symbolTable.Resolve(x.Name)
		if !ok {
			return c.Errorf(x, "unresolved reference %q", x.Name)
		}
		if symbol.Constant {
			return c.Errorf(nd, "cannot take the address of constant %q", x.Name)
		}
		switch symbol.Scope {
		case ScopeLocal:
			c.emit(nd, OpGetLocalPtr, symbol.Index)
		case ScopeFree:
			c.emit(nd, OpGetFreePtr, symbol.Index)
		case ScopeGlobal:
			c.emit(nd, OpGlobals)
			c.emit(nd, OpConstant, symbol.Index) // the global's name
			c.emit(nd, OpAddrOfIndex)
			return nil
		default:
			return c.Errorf(nd, "cannot take the address of %q", x.Name)
		}
		c.emit(nd, OpVarPtr)
		return nil
	case *node.SelectorExpr:
		if err := c.Compile(x.X); err != nil {
			return err
		}
		if err := c.Compile(x.Sel); err != nil {
			return err
		}
		c.emit(nd, OpAddrOfIndex)
		return nil
	case *node.IndexExpr:
		if err := c.Compile(x.X); err != nil {
			return err
		}
		if err := c.Compile(x.Index); err != nil {
			return err
		}
		c.emit(nd, OpAddrOfIndex)
		return nil
	case *node.ParenExpr:
		return c.compilePtr(&node.Ptr{TokenPos: nd.TokenPos, Expr: x.Expr})
	}
	return c.Errorf(nd, "cannot take the address of %s: & needs a variable, a field or an index", nd.Expr.String())
}

func (c *Compiler) compileIdent(nd *node.IdentExpr) error {
	if hidden, ok := c.typeParamCells[nd.Name]; ok {
		if _, local := c.symbolTable.Resolve(nd.Name); !local {
			nd = &node.IdentExpr{Name: hidden, NamePos: nd.NamePos}
		}
	}
	symbol, ok := c.symbolTable.Resolve(nd.Name)
	if !ok {
		if c.iotaVal < 0 || nd.Name != "iota" {
			return c.Errorf(nd, "unresolved reference %q", nd.Name)
		}
		c.emit(nd, OpConstant, c.addConstant(Int(c.iotaVal)))
		return nil
	}

	switch symbol.Scope {
	case ScopeGlobal:
		c.emit(nd, OpGetGlobal, symbol.Index)
	case ScopeLocal:
		c.emit(nd, OpGetLocal, symbol.Index)
	case ScopeBuiltin:
		c.emit(nd, OpGetBuiltin, symbol.Index)
	case ScopeFree:
		c.emit(nd, OpGetFree, symbol.Index)
	}
	return nil
}

func (c *Compiler) compileArrayLit(nd *node.ArrayExpr) error {
	var hasSpread bool
	for _, elem := range nd.Elements {
		if _, ok := elem.(*node.ArgVarLit); ok {
			hasSpread = true
			break
		}
	}

	if !hasSpread {
		for _, elem := range nd.Elements {
			if err := c.Compile(elem); err != nil {
				return err
			}
		}
		c.emit(nd, OpArray, len(nd.Elements))
		return nil
	}

	// `[1, 2, *a, 4, *b]` merges by concatenation: runs of plain elements are
	// built with OpArray and joined to spread operands with `+`.
	var (
		run     []node.Expr
		emitted bool
	)
	flush := func() error {
		if len(run) == 0 {
			return nil
		}
		for _, e := range run {
			if err := c.Compile(e); err != nil {
				return err
			}
		}
		c.emit(nd, OpArray, len(run))
		if emitted {
			c.emit(nd, OpBinary, int(token.Add))
		}
		emitted = true
		run = run[:0]
		return nil
	}
	for _, elem := range nd.Elements {
		if av, ok := elem.(*node.ArgVarLit); ok {
			if err := flush(); err != nil {
				return err
			}
			if !emitted {
				// start from an empty array so the first spread is copied,
				// never aliased
				c.emit(nd, OpArray, 0)
				emitted = true
			}
			if err := c.Compile(av.Value); err != nil {
				return err
			}
			c.emit(nd, OpBinary, int(token.Add))
		} else {
			run = append(run, elem)
		}
	}
	if err := flush(); err != nil {
		return err
	}
	if !emitted {
		c.emit(nd, OpArray, 0)
	}
	return nil
}

func (c *Compiler) compileDictLit(nd *node.DictExpr) error {
	var hasSpread bool
	for _, elt := range nd.Elements {
		if elt.Spread != nil {
			hasSpread = true
			break
		}
	}

	if !hasSpread {
		for _, elt := range nd.Elements {
			// key
			if err := c.Compile(elt.BuildKeyExpr()); err != nil {
				return err
			}
			// value
			if err := c.Compile(elt.Value); err != nil {
				return err
			}
		}
		c.emit(nd, OpDict, len(nd.Elements)*2)
		return nil
	}

	// `{a:1, *b, c:2, *d}` merges by concatenation: runs of plain key/value
	// elements are built with OpDict and joined to spread operands with `+`
	// (later keys win).
	var (
		run     []*node.DictElementLit
		emitted bool
	)
	flush := func() error {
		if len(run) == 0 {
			return nil
		}
		for _, elt := range run {
			if err := c.Compile(elt.BuildKeyExpr()); err != nil {
				return err
			}
			if err := c.Compile(elt.Value); err != nil {
				return err
			}
		}
		c.emit(nd, OpDict, len(run)*2)
		if emitted {
			c.emit(nd, OpBinary, int(token.Add))
		}
		emitted = true
		run = run[:0]
		return nil
	}
	for _, elt := range nd.Elements {
		if elt.Spread != nil {
			if err := flush(); err != nil {
				return err
			}
			if !emitted {
				// start from an empty dict so the first spread is copied,
				// never aliased
				c.emit(nd, OpDict, 0)
				emitted = true
			}
			if err := c.Compile(elt.Spread); err != nil {
				return err
			}
			c.emit(nd, OpBinary, int(token.Add))
		} else {
			run = append(run, elt)
		}
	}
	if err := flush(); err != nil {
		return err
	}
	if !emitted {
		c.emit(nd, OpDict, 0)
	}
	return nil
}

func (c *Compiler) compileKeyValuePairLit(elt *node.KeyValuePairLit) (err error) {
	// key
	switch t := elt.Key.(type) {
	case *node.IdentExpr:
		c.emit(elt, OpConstant, c.addConstant(Str(t.Name)))
	default:
		if err = c.Compile(elt.Key); err != nil {
			return
		}
	}

	if elt.Value == nil {
		c.emit(elt, OpYes)
		c.emit(elt, OpKeyValue, 1) // 1 => with value
	} else if flag, _ := elt.Value.(*node.FlagLit); flag != nil {
		if flag.Value {
			c.emit(elt, OpYes)
			c.emit(elt, OpKeyValue, 1) // 1 => with value
		} else {
			c.emit(elt, OpKeyValue, 0) // 0 => without value
		}
	} else {
		if err = c.Compile(elt.Value); err != nil {
			return err
		}
		c.emit(elt, OpKeyValue, 1) // 1 => with value
	}
	return
}

func (c *Compiler) compileKeyValueLit(elt *node.KeyValueLit) (err error) {
	// key
	switch t := elt.Key.(type) {
	case *node.IdentExpr:
		c.emit(elt, OpConstant, c.addConstant(Str(t.Name)))
	default:
		if err = c.Compile(elt.Key); err != nil {
			return
		}
	}

	if flag, _ := elt.Value.(*node.FlagLit); flag != nil {
		if flag.Value {
			c.emit(elt, OpYes)
			c.emit(elt, OpKeyValue, 1) // 1 => with value
		} else {
			c.emit(elt, OpKeyValue, 0) // 0 => without value
		}
	} else {
		// value
		if elt.Value == nil {
			c.emit(elt, OpYes)
		} else if err = c.Compile(elt.Value); err != nil {
			return err
		}
		c.emit(elt, OpKeyValue, 1) // 1 => with value
	}
	return
}

func (c *Compiler) compileKeyValueArrayLit(nd *node.KeyValueArrayLit) (err error) {
	length := len(nd.Elements)
	for _, elt := range nd.Elements {
		switch t := elt.(type) {
		// `key=no` is kept: it resets the key (IsReset), which a later merge
		// must still see
		case *node.KeyValuePairLit:
			if err = c.compileKeyValuePairLit(t); err != nil {
				return
			}
		case *node.KeyValueLit:
			if err = c.compileKeyValueLit(t); err != nil {
				return
			}
		case *node.NamedArgVarLit:
			if err = c.Compile(t); err != nil {
				return
			}
		default:
			return c.error(t, node.NewExpectedError(t, &node.KeyValuePairLit{}, &node.KeyValueLit{}, &node.NamedArgVarLit{}))
		}
	}

	c.emit(nd, OpKeyValueArray, length)
	return nil
}

func (c *Compiler) compileTypedIdentExpr(nd *node.TypedIdentExpr) error {
	types := make(node.Exprs, len(nd.Type))
	for i, expr := range nd.Type {
		types[i] = typeIndexUnions(expr.Expr)
	}
	values := []node.Expr{
		node.Str(nd.Ident.Name, nd.Ident.NamePos),
		node.Array(nd.Pos(), nd.End(), types...),
	}
	// Pass the nullable marker (`x? int`) as a third argument only when set, so
	// the common non-nullable case keeps the two-argument typedIdent call.
	if nd.Nullable {
		values = append(values, node.Bool(true, nd.Pos()))
	}
	return c.compileCallExpr(&node.CallExpr{
		Func: node.EIdent(BuiltinTypedIdent.String(), nd.Pos()),
		CallArgs: node.CallArgs{
			Args: node.CallExprPositionalArgs{
				Values: values,
			},
		},
	})
}

func (c *Compiler) compileNamedArgVarLit(nd *node.NamedArgVarLit) (err error) {
	if err = c.Compile(nd.Value); err != nil {
		return
	}
	c.emit(nd, OpNamedParamsVar)
	return
}

func (c *Compiler) compileNamedParamValue(nd *namedParamValue) (err error) {
	if err = c.Compile(&nd.StrLit); err != nil {
		return
	}
	c.emit(nd, OpNamedParamValue)
	return nil
}
func (c *Compiler) compileExportStmt(nd *node.ExportStmt) (err error) {
	// `export prop name = init` declares a real module local `var name = init`
	// (the Prelude) that the exported prop's getter/setter close over, making it
	// a live binding. Compile the declaration inline at the export's position —
	// even in the main module, where the export itself is ignored — so the local
	// still exists for the rest of the module.
	if nd.Prelude != nil {
		if err = c.Compile(nd.Prelude); err != nil {
			return
		}
	}

	// The main module is the program entry point, not an importable module, so
	// its exports have no consumer. Skip compiling them (emit no export ops) but
	// do not fail: report a warning the caller can surface (CLI/IDE STDERR).
	if c.module != nil && c.module.IsMain() {
		c.warnf(nd, "export ignored in main module %q", c.module.Name)
		return nil
	}

	// Non-main modules accumulate their exports; they are lowered together as a
	// single dict + one OpExtendModule after the last export (see flushExports).
	elems, err := c.exportElements(nd)
	if err != nil {
		return err
	}
	if nd.Const {
		c.pendingConstExports = append(c.pendingConstExports, elems...)
	} else {
		c.pendingExports = append(c.pendingExports, elems...)
	}
	return nil
}

// exportElements converts one `export` statement into the dict element(s) it
// contributes to the module's combined export dict. It mirrors the accepted
// export forms: `export {…}` (merge), `export (expr)` (spread-merge),
// `export name`/`export name = v`/`export func f(){…}` (named entry), and
// `export [expr] = v` (computed-key entry).
func (c *Compiler) exportElements(nd *node.ExportStmt) ([]*node.DictElementLit, error) {
	key := nd.KeyExpr
	value := nd.ValueExpr
	if key == nil {
		switch t := nd.ValueExpr.(type) {
		case *node.DictExpr:
			// export {f:5, g:6} -> inline its entries into the combined dict.
			return t.Elements, nil
		case *node.ParenExpr:
			// export (expr) -> merge the dict the expression yields (`*expr`).
			return []*node.DictElementLit{{Spread: t}}, nil
		case *node.FuncWithMethodsExpr:
			if t.NameExpr == nil {
				return nil, c.Errorf(t, "*ExportStmt of value as %T require NameExpr field", t)
			}
			id, ok := t.NameExpr.(*node.IdentExpr)
			if !ok {
				return nil, c.Errorf(t, "*ExportStmt of value as %T require NameExpr field as *Ident", t)
			}
			key = id
		case *node.FuncExpr:
			if t.Type.NameExpr == nil {
				return nil, c.Errorf(t, "*ExportStmt of value as %T require NameExpr field", t)
			}
			id, ok := t.Type.NameExpr.(*node.IdentExpr)
			if !ok {
				return nil, c.Errorf(t, "*ExportStmt of value as %T require NameExpr field as *Ident", t)
			}
			key = id
		default:
			return nil, c.Errorf(t, "*ExportStmt of value must be *DictExpr | *ParenExpr | *FuncWithMethodsExpr | *FuncExpr")
		}
	}

	if ident, _ := key.(*node.IdentExpr); ident != nil {
		// Named export: static string key; a bare `export a` exports the value of
		// the local `a`.
		v := value
		if v == nil {
			v = ident
		}
		return []*node.DictElementLit{{Key: node.Str(ident.Name, ident.NamePos), Value: v}}, nil
	}

	if value == nil {
		return nil, c.Errorf(nd, "*ExportStmt require value")
	}
	// Computed key (`export [expr] = v`): wrap the key in parentheses so it is
	// evaluated (a bare ident key would otherwise be a static name).
	return []*node.DictElementLit{{
		Key:   node.EParen(key, key.Pos(), key.End()),
		Value: value,
	}}, nil
}

// flushExports emits the module's accumulated exports as a single dict literal
// followed by one OpExtendModule (merging every entry into the module object).
// It is a no-op when there are no pending exports.
func (c *Compiler) flushExports(nd ast.Node) error {
	if len(c.pendingExports) > 0 {
		dict := &node.DictExpr{Elements: c.pendingExports}
		c.pendingExports = nil
		if err := c.hoistExported(dict); err != nil {
			return err
		}
		if err := c.Compile(dict); err != nil {
			return err
		}
		c.emit(nd, OpExtendModule)
		c.emit(nd, OpPop)
	}
	if len(c.pendingConstExports) > 0 {
		dict := &node.DictExpr{Elements: c.pendingConstExports}
		c.pendingConstExports = nil
		if err := c.hoistExported(dict); err != nil {
			return err
		}
		if err := c.Compile(dict); err != nil {
			return err
		}
		c.emit(nd, OpExtendModuleConst)
		c.emit(nd, OpPop)
	}
	return nil
}

func (c *Compiler) compileToRawExpr(nd *node.ToRaw) (err error) {
	e := nd.Expr
try:
	switch et := e.(type) {
	case *node.StrLit:
		c.emit(nd, OpConstant, c.addConstant(RawStr(et.Value())))
	case *node.RawStrLit:
		c.emit(nd, OpConstant, c.addConstant(RawStr(et.Value())))
	case *node.ParenExpr:
		e = et.Expr
		goto try
	default:
		if err = c.Compile(et); err != nil {
			return
		}
		c.emit(nd, OpToRawStr)
	}
	return
}

func (c *Compiler) helperBuildKwargsStmts(count int, get func(index int) (name *node.IdentExpr, value node.Expr)) (stmts []node.Stmt) {
	for i := 0; i < count; i++ {
		name, value := get(i)
		if value == nil {
			value = &node.NilLit{}
		} else if cv, _ := value.(*node.ComputedExpr); cv != nil {
			value = &node.CallExpr{Func: cv}
		}
		// `name ?!= default`: a named param not given (or reset) is `no`;
		// one given `nil` keeps it
		stmts = append(stmts, &node.AssignStmt{
			TokenPos: name.Pos(),
			Token:    token.NoCoalesceAssign,
			LHS:      []node.Expr{name},
			RHS:      []node.Expr{value},
		})
	}
	return
}

// returnTypeChecked reports whether a function of the return types rets checks
// what it returns: one type (a union is one) but `<any>`, or a list of several
// — the number of its values, and each.
func returnTypeChecked(rets []*ReturnVar) bool {
	if len(rets) != 1 {
		return len(rets) > 1
	}
	for _, s := range rets[0].TypesSymbols {
		if s.Scope == ScopeBuiltin && s.Name == TAny.Name() {
			return false
		}
	}
	return len(rets[0].TypesSymbols) > 0
}

// returnTypesOf builds the compiled return-type list from the function type's
// return idents. A bare entry ("<int>") yields an anonymous return whose type
// is the ident itself; a typed entry ("<x int|bool>") yields a named return
// whose types come from the type list. Type names are resolved in the enclosing
// scope, mirroring parameter type resolution.
func (c *Compiler) returnTypesOf(nd ast.Node, rets []*node.TypedIdentExpr) (types []*ReturnVar, err error) {
	if len(rets) == 0 {
		return nil, nil
	}

	types = make([]*ReturnVar, len(rets))
	for i, ti := range rets {
		rt := &ReturnVar{}

		var typeExprs []*node.TypeExpr
		if len(ti.Type) == 0 {
			// A bare entry ("<int>") names the type with the ident itself.
			typeExprs = []*node.TypeExpr{node.EType(node.EIdent(ti.Ident.Name, ti.Ident.Pos()))}
		} else {
			rt.Name = ti.Ident.Name
			typeExprs = ti.Type
		}

		for _, t := range typeExprs {
			var syms []*SymbolInfo
			if syms, err = c.typeExprSymbols(t); err != nil {
				return
			}
			rt.TypesSymbols = append(rt.TypesSymbols, syms...)
		}
		if ti.Nullable {
			rt.TypesSymbols = append(rt.TypesSymbols, nilTypeSymbol())
		}

		types[i] = rt
	}

	return
}

// withTypeParams installs the type parameters of a signature so that its
// parameter and return types resolve their names to the corresponding
// constraints (see typeExprSymbols). It returns a restore function to be
// deferred: `defer c.withTypeParams(nd.TypeParams)()`.
func (c *Compiler) withTypeParams(tps []*node.TypedIdentExpr) func() {
	if len(tps) == 0 {
		return func() {}
	}
	saved := c.typeParams
	c.typeParams = make(map[string][]*node.TypeExpr, len(tps))
	for _, tp := range tps {
		c.typeParams[tp.Ident.Name] = tp.Type
	}
	return func() { c.typeParams = saved }
}

// typeExprSymbols resolves a single type expression to its symbol(s). A type
// expression that names a type parameter of the signature currently being
// compiled (Compiler.typeParams) expands to the symbols of its constraint types;
// a structural type (meti/interface literal) compiles to a constant; any other
// type name resolves in the enclosing scope.
func (c *Compiler) typeExprSymbols(t *node.TypeExpr) ([]*SymbolInfo, error) {
	return c.typeExprSymbolsV(t, nil)
}

func (c *Compiler) typeExprSymbolsV(t *node.TypeExpr, visiting map[string]bool) (symbols []*SymbolInfo, err error) {
	// `type<X>` / `type<X|Y>`: one MetaType constant per target, so a union expands
	// to several meta symbols (each a distinct dispatch key), matched like any
	// union of parameter types.
	if mt, _ := t.Expr.(*node.MetaTypeExpr); mt != nil {
		for _, target := range mt.Targets {
			id := target.Ident()
			if id == nil {
				return nil, c.Errorf(mt, "type<…>: expected a type reference")
			}
			// a category — `type<class>`, `type<enum>`, `type<interface>`,
			// `type<typedArray>` —, unless a variable of that name says otherwise
			if _, isKind := MetaKinds[id.Name]; isKind {
				if _, found := c.symbolTable.Resolve(id.Name); !found {
					symbols = append(symbols, &SymbolInfo{
						Name:  "type<" + id.Name + ">",
						Index: c.addConstant(MetaType{Kind: id.Name}),
						Scope: ScopeConstant,
					})
					continue
				}
			}
			var sym *Symbol
			if sym, err = c.requireSymbol(id, id.Name); err != nil {
				return
			}
			si := sym.SymbolInfo
			symbols = append(symbols, &SymbolInfo{
				Name:  "type<" + id.Name + ">",
				Index: c.addConstant(MetaType{TargetSym: &si}),
				Scope: ScopeConstant,
			})
		}
		return
	}
	// `mod.Type`, `Range[int]`: a type computed — a selector or an index —,
	// its value where the type is written (computedTypeSymbol)
	switch t.Expr.(type) {
	// a contract written where a type goes (`(f contract { … })`): a value,
	// built where it is written
	case *node.SelectorExpr, *node.IndexExpr, *node.ContractExpr, *node.TypeArgsExpr, *node.TypedDictTypeExpr:
		var s *SymbolInfo
		if s, err = c.computedTypeSymbol(t.Expr); err != nil {
			return
		}
		return []*SymbolInfo{s}, nil
	}
	if id := t.Ident(); id != nil {
		// a type parameter of a function (issue #23): its cell
		if hidden, ok := c.typeParamCells[id.Name]; ok && c.typeParams[id.Name] == nil {
			if s, found := c.symbolTable.Resolve(hidden); found {
				return []*SymbolInfo{&s.SymbolInfo}, nil
			}
		}
		// Expand a type-parameter reference to its constraint types. `visiting`
		// guards against a constraint that (transitively) names itself.
		if c.typeParams != nil && !visiting[id.Name] {
			if constraint, ok := c.typeParams[id.Name]; ok {
				if visiting == nil {
					visiting = map[string]bool{}
				}
				visiting[id.Name] = true
				for _, ct := range constraint {
					var syms []*SymbolInfo
					if syms, err = c.typeExprSymbolsV(ct, visiting); err != nil {
						return
					}
					symbols = append(symbols, syms...)
				}
				delete(visiting, id.Name)
				return
			}
		}
		var symbol *Symbol
		if symbol, err = c.requireSymbol(id, id.Name); err != nil {
			return
		}
		return []*SymbolInfo{&symbol.SymbolInfo}, nil
	}
	// A structural type literal (meti / interface / met<…>).
	var s *SymbolInfo
	if s, err = c.structuralTypeSymbol(t.Expr); err != nil {
		return
	}
	return []*SymbolInfo{s}, nil
}

// typeIndexUnions is e, an expression written where a type goes, with the
// index that is types joined by `|` — `Range[int|float]` — the union of them
// it means (`Range[type <int|float>]`): in a type, `a|b` names types, never
// a bitwise or. Out of a type, an index is as it is written.
func typeIndexUnions(e node.Expr) node.Expr {
	ix, ok := e.(*node.IndexExpr)
	if !ok {
		return e
	}
	cp := *ix
	cp.X = typeIndexUnions(ix.X)
	if members := orMembers(ix.Index); len(members) > 1 {
		u := &node.TypeUnionExpr{TypePos: ix.Index.Pos()}
		for _, m := range members {
			u.Types = append(u.Types, node.EType(typeIndexUnions(m)))
		}
		cp.Index = u
	} else {
		cp.Index = typeIndexUnions(ix.Index)
	}
	return &cp
}

// orMembers are the operands of e joined by `|` (e alone, when it is not).
func orMembers(e node.Expr) []node.Expr {
	if b, ok := e.(*node.BinaryExpr); ok && b.Token == token.Or {
		return append(orMembers(b.LHS), orMembers(b.RHS)...)
	}
	return []node.Expr{e}
}

// computedTypeSeq names the variables of the computed types.
var computedTypeSeq atomic.Int64

// computedTypeMark parts the name of a computed type's variable — the type as
// written — from its number: "time.cdate#3".
const computedTypeMark = "#"

// TypeName is the name of the type a symbol is: a computed type's as it was
// written (computedTypeSymbol), without its number.
func TypeName(s *SymbolInfo) string {
	if name, ok := typeParamName(s.Name); ok {
		return name
	}
	if i := strings.LastIndex(s.Name, computedTypeMark); i > 0 {
		return s.Name[:i]
	}
	return s.Name
}

// computedTypeSymbol is the symbol of a type that is an expression — a
// selector (`time.cdate`, `lc.PostList`), an index (`Range[int]`) —:
// a variable of its own (the type as written, numbered), defined where the type is written with the
// expression's value, read as any variable a type names is (a closure
// captures it; an interface binds its cell). A symbol of the expression's
// root alone would be the module, not the type.
// typeDepsState is what compileFunc gathers of a generic function's
// signature: its type parameters, and the types computed from them.
type typeDepsState struct {
	names []string
	deps  []typeDep
}

// typeDep is a type computed from type parameters: the variable holding it and
// the closure computing it, given the type parameters in order.
type typeDep struct {
	computed, thunk string
}

// namesAny reports whether e names any of names.
func namesAny(e node.Expr, names []string) (found bool) {
	node.Walk(e, func(n ast.Node) bool {
		if id, ok := n.(*node.IdentExpr); ok {
			for _, name := range names {
				if id.Name == name {
					found = true
				}
			}
		}
		return !found
	})
	return
}

// compileTypeDep defines, beside the computed type named computed, the closure
// `(T1, T2, …) => e` that computes it again from the type parameters.
func (c *Compiler) compileTypeDep(d *typeDepsState, computed string, e node.Expr) error {
	thunk := computed + ":dep"
	params := make([]*node.TypedIdentExpr, len(d.names))
	for i, name := range d.names {
		params[i] = &node.TypedIdentExpr{Ident: node.EIdent(name, e.Pos())}
	}
	c.typeDeps = nil
	defer func() { c.typeDeps = d }()
	fn := &node.ClosureExpr{
		Params: node.FuncParams{Args: node.ArgsList{Values: params}},
		Lambda: node.Token{Token: token.Lambda},
		Body:   e,
	}
	id := node.EIdent(thunk, e.Pos())
	if err := c.Compile(&node.AssignStmt{LHS: []node.Expr{id}, RHS: []node.Expr{fn}, Token: token.Define, TokenPos: e.Pos()}); err != nil {
		return err
	}
	d.deps = append(d.deps, typeDep{computed: computed, thunk: thunk})
	return nil
}

func (c *Compiler) computedTypeSymbol(e node.Expr) (*SymbolInfo, error) {
	e = typeIndexUnions(e)
	// named as written — what a message says (TypeName) —, made unique
	name := e.String() + computedTypeMark + strconv.FormatInt(computedTypeSeq.Add(1), 10)
	id := node.EIdent(name, e.Pos())
	if err := c.Compile(&node.AssignStmt{LHS: []node.Expr{id}, RHS: []node.Expr{e}, Token: token.Define, TokenPos: e.Pos()}); err != nil {
		return nil, err
	}
	if d := c.typeDeps; d != nil && namesAny(e, d.names) {
		if err := c.compileTypeDep(d, name, e); err != nil {
			return nil, err
		}
	}
	sym, ok := c.symbolTable.Resolve(name)
	if !ok {
		return nil, c.Errorf(e, "the type %s: no variable", e.String())
	}
	return &sym.SymbolInfo, nil
}

func (c *Compiler) paramSymbolsOfTypedIdent(nd ast.Node, ti *node.TypedIdentExpr) (name string, symbols []*SymbolInfo, err error) {
	name, symbols, err = c.nameSymbolsOfTypedIdent(nd, ti)
	if err == nil && ti.Nullable {
		symbols = append(symbols, nilTypeSymbol())
	}
	return
}

func (c *Compiler) nameSymbolsOfTypedIdent(nd ast.Node, ti *node.TypedIdentExpr) (name string, symbols []*SymbolInfo, err error) {
	name = ti.Ident.Name

	if len(ti.Type) == 0 {
		ti.Type = append(ti.Type, node.EType(node.EIdent("any", ti.Pos())))
	}

	// Each declared type resolves to one symbol, except a type-parameter name,
	// which expands to the symbols of its constraint types (see typeExprSymbols).
	for _, t := range ti.Type {
		var syms []*SymbolInfo
		if syms, err = c.typeExprSymbols(t); err != nil {
			return
		}
		symbols = append(symbols, syms...)
	}

	return
}

// structuralTypeSymbol compiles a structural type literal (a `meti`/`interface`
// value used as a type) to a bytecode constant and returns a ScopeConstant
// symbol referencing it, so runtime type-checking can resolve the interface and
// check structurally (via TypeAssigner.CanAssign).
func (c *Compiler) structuralTypeSymbol(e node.Expr) (*SymbolInfo, error) {
	var (
		obj  Object
		name string
	)
	switch t := e.(type) {
	case *node.MethodInterfaceExpr:
		mi, err := c.buildMethodInterface(t)
		if err != nil {
			return nil, err
		}
		obj, name = mi, mi.MIName
	case *node.InterfaceExpr:
		iface, err := c.buildInterface(t)
		if err != nil {
			return nil, err
		}
		obj, name = iface, iface.IName
	// `perm enum { Read, Write }` — an enum declared where its type is used.
	// It is a type like any other here: an *Enum answers CanAssign, so the
	// field accepts exactly the values the enum names.
	case *node.EnumExpr:
		name = c.newEnumName()
		enum, err := c.buildEnum(t, name)
		if err != nil {
			return nil, err
		}
		obj = enum
	// `<(x int) <ret any>>` — a function header written where a type goes: a
	// value satisfies it by being a callable of that signature.
	case *node.FuncHeaderExpr:
		h, err := c.buildFuncHeaderObject(t)
		if err != nil {
			return nil, err
		}
		ft := &FuncType{Header: h}
		obj, name = ft, ft.Name()
	// `[]int`, `[][]str`, `[]<int|str>` — an array nested to the written depth
	// whose leaves are of the element types. The element types are resolved the
	// way a parameter's are, as symbols, so an element may be anything a
	// parameter may be.
	// `*int`, `*<int|str>` — a pointer whose current value is of those types,
	// resolved as symbols like a parameter's.
	case *node.PtrTypeExpr:
		pt := &PtrType{}
		for _, et := range t.Types {
			syms, err := c.typeExprSymbols(et)
			if err != nil {
				return nil, err
			}
			pt.Elem = append(pt.Elem, syms...)
			pt.ElemNames = append(pt.ElemNames, et.String())
		}
		obj, name = pt, pt.Name()
	case *node.ArrayTypeExpr:
		st := &ArrayType{Depth: t.Depth}
		for _, et := range t.Types {
			syms, err := c.typeExprSymbols(et)
			if err != nil {
				return nil, err
			}
			for _, sym := range syms {
				st.Elem = append(st.Elem, sym)
			}
			st.ElemNames = append(st.ElemNames, et.String())
		}
		if err := c.arrayTypeLevels(st, t.Depth, t.Dims); err != nil {
			return nil, err
		}
		// `[]any` is the builtin `array` itself: `array === type []any`
		if s := c.anyArraySymbol(st); s != nil {
			return s, nil
		}
		obj, name = st, st.Name()
	default:
		return nil, c.Errorf(e, "unsupported structural type %T", e)
	}
	return &SymbolInfo{Name: name, Index: c.addConstant(obj), Scope: ScopeConstant}, nil
}

// anyArraySymbol is the symbol of the builtin `array` when st is `[]any` (one
// level, no size, the builtin any); nil otherwise.
func (c *Compiler) anyArraySymbol(st *ArrayType) *SymbolInfo {
	if st.Depth != 1 || st.Levels != nil || len(st.Elem) != 1 {
		return nil
	}
	e := st.Elem[0]
	anyIdx, arrIdx := c.symbolTable.builtins["any"], c.symbolTable.builtins["array"]
	if e.Scope != ScopeBuiltin || anyIdx == 0 || arrIdx == 0 || e.Index != int(anyIdx) {
		return nil
	}
	return &SymbolInfo{Name: "array", Index: int(arrIdx), Scope: ScopeBuiltin}
}

func simplifyExpr(e node.Expr) node.Expr {
do:
	switch t := e.(type) {
	case *node.ParenExpr:
		switch t2 := t.Expr.(type) {
		case *node.ParenExpr, *node.UnaryExpr:
			e = t2
			goto do
		}
	}
	return e
}

// arrayTypeLevels sets the sizes of the levels of st from dims (nil: none): a
// size is an int — a literal, or arithmetic of literals, resolved here — or the
// name of a variable, read when a value is checked (SizeSyms).
func (c *Compiler) arrayTypeLevels(st *ArrayType, depth int, dims []*node.ArrayDim) error {
	if len(dims) == 0 {
		return nil
	}
	st.LevelsText = node.ArrayDimsString(depth, dims)
	st.Levels = make([]ArrayLevel, depth)
	for i, d := range dims {
		if d == nil {
			continue
		}
		l := &st.Levels[i]
		var err error
		if d.Range {
			if l.Min, err = c.ArraySizeRef(st, d.Min); err != nil {
				return err
			}
			if l.Max, err = c.ArraySizeRef(st, d.Max); err != nil {
				return err
			}
			if l.Min.Set && l.Max.Set && l.Min.Sym < 0 && l.Max.Sym < 0 && l.Min.N > l.Max.N {
				return c.Errorf(d.Min, "array type %s: the minimum %d is greater than the maximum %d",
					st.LevelsText, l.Min.N, l.Max.N)
			}
		} else if l.Eq, err = c.ArraySizeRef(st, d.Exact); err != nil {
			return err
		}
	}
	return nil
}

// ArraySizeRef is a size of a level: a number (an int literal, or arithmetic
// of them), or the variable a name is (its symbol, in st.SizeSyms).
func (c *Compiler) ArraySizeRef(st *ArrayType, e node.Expr) (ArraySizeRef, error) {
	if e == nil {
		return ArraySizeRef{Sym: -1}, nil
	}
	if n, ok := constIntExpr(e); ok {
		if n < 0 {
			return ArraySizeRef{}, c.Errorf(e, "array type: the size %s is negative", e.String())
		}
		return ArraySizeRef{Set: true, N: n, Sym: -1}, nil
	}
	if id, ok := simplifyExpr(e).(*node.IdentExpr); ok {
		sym, err := c.requireSymbol(id, id.Name)
		if err != nil {
			return ArraySizeRef{}, err
		}
		for i, s := range st.SizeSyms {
			if s.Name == sym.Name && s.Scope == sym.Scope && s.Index == sym.Index {
				return ArraySizeRef{Set: true, Sym: i}, nil
			}
		}
		st.SizeSyms = append(st.SizeSyms, &sym.SymbolInfo)
		return ArraySizeRef{Set: true, Sym: len(st.SizeSyms) - 1}, nil
	}
	return ArraySizeRef{}, c.Errorf(e,
		"array type: a size is an int, arithmetic of ints, or the name of a variable — not %s (name it: `n := %s`, then `[n]`)",
		e.String(), e.String())
}

// constIntExpr is the value of an int expression of literals: a literal, `-`
// and `+` of one, and `+ - * / %` of two; false for anything else.
func constIntExpr(e node.Expr) (int64, bool) {
	switch t := e.(type) {
	case *node.IntLit:
		return t.Value, true
	case *node.UintLit:
		if t.Value > 1<<62 {
			return 0, false
		}
		return int64(t.Value), true
	case *node.ParenExpr:
		return constIntExpr(t.Expr)
	case *node.UnaryExpr:
		n, ok := constIntExpr(t.Expr)
		if !ok {
			return 0, false
		}
		switch t.Token {
		case token.Sub:
			return -n, true
		case token.Add:
			return n, true
		}
	case *node.BinaryExpr:
		a, ok1 := constIntExpr(t.LHS)
		b, ok2 := constIntExpr(t.RHS)
		if !ok1 || !ok2 {
			return 0, false
		}
		switch t.Token {
		case token.Add:
			return a + b, true
		case token.Sub:
			return a - b, true
		case token.Mul:
			return a * b, true
		case token.Quo:
			if b != 0 {
				return a / b, true
			}
		case token.Rem:
			if b != 0 {
				return a % b, true
			}
		}
	}
	return 0, false
}

// captureStructuralType is the symbol of the structural type constant sym
// (an array or a pointer type) with the symbols of the variables it names
// mapped by capture — a copy of the constant; sym itself when it names none.
func (c *Compiler) captureStructuralType(sym *SymbolInfo, capture func(*SymbolInfo) *SymbolInfo) *SymbolInfo {
	mapSyms := func(syms ParamType) (ParamType, bool) {
		var out ParamType
		for i, s := range syms {
			if n := capture(s); n != s {
				if out == nil {
					out = append(ParamType{}, syms...)
				}
				out[i] = n
			}
		}
		if out == nil {
			return syms, false
		}
		return out, true
	}
	var obj Object
	switch t := c.constants[sym.Index].(type) {
	case MetaType:
		// `type<X>`: X read from the closure
		if t.TargetSym == nil {
			return sym
		}
		n := capture(t.TargetSym)
		if n == t.TargetSym {
			return sym
		}
		t.TargetSym = n
		obj = t
	case *ArrayType:
		elem, ok1 := mapSyms(t.Elem)
		sizes, ok2 := mapSyms(t.SizeSyms)
		if !ok1 && !ok2 {
			return sym
		}
		cp := *t
		cp.Elem, cp.SizeSyms = elem, sizes
		obj = &cp
	case *PtrType:
		elem, ok := mapSyms(t.Elem)
		if !ok {
			return sym
		}
		cp := *t
		cp.Elem = elem
		obj = &cp
	default:
		return sym
	}
	cp := *sym
	cp.Index = c.addConstant(obj)
	return &cp
}
