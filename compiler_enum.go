package gad

import (
	"github.com/gad-lang/gad/parser/node"
	"github.com/gad-lang/gad/token"
)

// compileEnumStmt compiles the statement form `enum Name { … }` to
// `const Name = <enum expression>`.
func (c *Compiler) compileEnumStmt(nd *node.EnumStmt) error {
	name, _ := nd.NameExpr.(*node.IdentExpr)
	if name == nil {
		return c.Errorf(nd, "enum statement requires a name identifier")
	}
	if err := c.Compile(&node.DeclStmt{
		Decl: &node.GenDecl{
			Tok: token.Const,
			Specs: []node.Spec{
				&node.ValueSpec{
					Idents: []*node.IdentExpr{name},
					Values: []node.Expr{&nd.EnumExpr},
				},
			},
		},
	}); err != nil {
		return err
	}
	// the const holds the enum built at compile time (compileEnumExpr): a
	// selector of one of its members is a constant (enumMember)
	if sym := c.symbolTable.lookup(name.Name); sym != nil && c.enumBuilt != nil {
		if c.enums == nil {
			c.enums = map[*Symbol]*Enum{}
		}
		c.enums[sym] = c.enumBuilt
	}
	return nil
}

// enumMember is the member `Enum.Member` names when Enum is a const an
// `enum` statement bound — here or in an enclosing compiler —, and Member one
// of its members: a value fixed at compile time; false otherwise.
func (c *Compiler) enumMember(e node.Expr) (*EnumValue, bool) {
	sel, ok := e.(*node.SelectorExpr)
	if !ok {
		return nil, false
	}
	id, ok := sel.X.(*node.IdentExpr)
	if !ok {
		return nil, false
	}
	member, ok := sel.Sel.(*node.StrLit)
	if !ok {
		return nil, false
	}
	enum := c.enumNamed(id)
	if enum == nil {
		return nil, false
	}
	v, ok := enum.Values[member.Value()]
	return v, ok
}

// enumNamed is the enum fixed at compile time the name id is a const of,
// bound by an `enum` statement; nil when it is none.
func (c *Compiler) enumNamed(id *node.IdentExpr) *Enum {
	sym := c.symbolTable.lookup(id.Name)
	if sym == nil {
		return nil
	}
	for cc := c; cc != nil; cc = cc.parent {
		if enum := cc.enums[sym]; enum != nil {
			return enum
		}
	}
	return nil
}

// compileEnumExpr builds the enum value at compile time and pushes it as a
// constant. One whose members are known only where it is declared — a
// `*Parent` that is no enum of the module, a `**Expr` that is no constant — is
// built there: :enumBuild(enum, recipe, value…) (EnumBuildFunc).
func (c *Compiler) compileEnumExpr(nd *node.EnumExpr) error {
	c.enumBuilt = nil
	var name string
	if id, _ := nd.NameExpr.(*node.IdentExpr); id != nil {
		name = id.Name
	}
	steps, args, err := c.enumSteps(nd)
	if err != nil {
		return err
	}
	if args == nil {
		enum, err := c.enumOfSteps(nd, name, steps)
		if err != nil {
			return err
		}
		c.emit(nd, OpConstant, c.addConstant(enum))
		c.enumBuilt = enum
		return nil
	}

	shell := NewEnum(name, c.module)
	if shell.Meta, err = c.evalMeta(nd, nd.Meta); err != nil {
		return err
	}
	c.emit(nd, OpGetBuiltin, int(BuiltinEnumBuild))
	c.emit(nd, OpConstant, c.addConstant(shell))
	c.emit(nd, OpConstant, c.addConstant(enumRecipe(steps)))
	for _, a := range args {
		if err := c.Compile(a); err != nil {
			return err
		}
	}
	c.emit(nd, OpCall, 2+len(args), 0)
	c.enumBuilt = nil // an anonymous one of an argument
	return nil
}

// buildEnum builds the enum nd at compile time: one written where a type goes
// is a constant, so are its members.
func (c *Compiler) buildEnum(nd *node.EnumExpr, name string) (*Enum, error) {
	steps, args, err := c.enumSteps(nd)
	if err != nil {
		return nil, err
	}
	if args != nil {
		return nil, c.Errorf(args[0], "enum %s: a *Parent that is no enum of the module and a **Expr that is no constant need an enum declared, not one written as a type", name)
	}
	return c.enumOfSteps(nd, name, steps)
}

// enumOfSteps builds the enum nd of its items (enumBuilder), one by one: an
// error is of its item.
func (c *Compiler) enumOfSteps(nd *node.EnumExpr, name string, steps []enumStep) (*Enum, error) {
	enum := NewEnum(name, c.module)
	enum.Decl = int(nd.Pos())
	var err error
	if enum.Meta, err = c.evalMeta(nd, nd.Meta); err != nil {
		return nil, err
	}
	b := newEnumBuilder(enum)
	for i, s := range steps {
		if err := b.add(s); err != nil {
			msg := err.Error()
			if e, ok := err.(*Error); ok {
				msg = e.Message
			}
			return nil, c.Errorf(nd.Fields[i], "%s", msg)
		}
	}
	return b.finish(), nil
}

// enumSteps are the items of the enum nd as the builder takes them; args, not
// nil when one is known only where the enum is declared, the expression of
// each `*Parent` and `**Expr`.
func (c *Compiler) enumSteps(nd *node.EnumExpr) (steps []enumStep, args []node.Expr, err error) {
	constant := true
	for _, f := range nd.Fields {
		var s enumStep
		switch {
		case f.Parent != nil:
			s.kind, s.src = enumStepParent, enumItemSrc("*", f.Parent)
			args = append(args, f.Parent)
			p, ok, perr := c.constantParent(f.Parent)
			if perr != nil {
				return nil, nil, perr
			}
			s.from = p
			constant = constant && ok
		case f.Spread != nil:
			s.kind, s.src = enumStepSpread, enumItemSrc("**", f.Spread)
			args = append(args, f.Spread)
			v, verr := c.metaValue(f, f.Spread)
			s.from = v
			constant = constant && verr == nil
		default:
			s.kind, s.bit, s.sign = enumStepField, f.Bit, f.Sign
			if !f.Name.Empty {
				s.name = f.Name.Name
			}
			if f.Value != nil {
				if s.value, err = c.enumValueTree(f.Value); err != nil {
					return nil, nil, err
				}
			}
			if s.meta, err = c.evalMeta(nd, f.Meta); err != nil {
				return nil, nil, err
			}
		}
		steps = append(steps, s)
	}
	if constant {
		args = nil
	}
	return
}

// enumItemSrc is an item `*Parent` / `**Expr` as the errors name it, a long
// expression cut.
func enumItemSrc(star string, e node.Expr) string {
	src := node.Code(e)
	if r := []rune(src); len(r) > 40 {
		src = string(r[:39]) + "…"
	}
	return star + src
}

// constantParent is the value of `*Parent` when it is known at compile time:
// an enum of the module, one written there, or an array of them.
func (c *Compiler) constantParent(e node.Expr) (Object, bool, error) {
	switch t := e.(type) {
	case *node.IdentExpr:
		if enum := c.enumNamed(t); enum != nil {
			return enum, true, nil
		}
	case *node.ParenExpr:
		return c.constantParent(t.Expr)
	case *node.EnumExpr:
		_, args, err := c.enumSteps(t)
		if err != nil || args != nil {
			return nil, false, err
		}
		enum, err := c.buildEnum(t, "")
		return enum, err == nil, err
	case *node.ArrayExpr:
		arr := make(Array, 0, len(t.Elements))
		for _, el := range t.Elements {
			v, ok, err := c.constantParent(el)
			if !ok || err != nil {
				return nil, false, err
			}
			arr = append(arr, v)
		}
		return arr, true, nil
	}
	return nil, false, nil
}

// enumValueTree lowers the written value of a field to what enumBuilder.eval
// takes: an int, a uint, the name of a member (a Str), or an operation of them
// (`[op, x]`, `[op, x, y]`).
func (c *Compiler) enumValueTree(e node.Expr) (Object, error) {
	switch t := e.(type) {
	case *node.IntLit:
		return Int(t.Value), nil
	case *node.UintLit:
		return Uint(t.Value), nil
	case *node.IdentExpr:
		return Str(t.Name), nil
	case *node.ParenExpr:
		return c.enumValueTree(t.Expr)
	case *node.UnaryExpr:
		x, err := c.enumValueTree(t.Expr)
		if err != nil {
			return nil, err
		}
		switch t.Token {
		case token.Sub, token.Add, token.Xor:
			return Array{Str(t.Token.String()), x}, nil
		}
		return nil, c.Errorf(e, "unsupported enum unary operator %s", t.Token)
	case *node.BinaryExpr:
		l, err := c.enumValueTree(t.LHS)
		if err != nil {
			return nil, err
		}
		r, err := c.enumValueTree(t.RHS)
		if err != nil {
			return nil, err
		}
		switch t.Token {
		case token.Add, token.Sub, token.Mul, token.Quo, token.Rem,
			token.Or, token.And, token.Xor, token.Shl, token.Shr:
			return Array{Str(t.Token.String()), l, r}, nil
		}
		return nil, c.Errorf(e, "unsupported enum binary operator %s", t.Token)
	}
	return nil, c.Errorf(e, "invalid enum value expression %T", e)
}
