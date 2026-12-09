package gad

import (
	"reflect"
	"strconv"

	"github.com/gad-lang/gad/parser/node"
)

// NewName is the name `new(…)` is written by where a type is given — a
// field's default, a param's, a named param's, a typed var's or const's —: a
// value of that type made by its arguments.
const NewName = "new"

// newValueName is the builtin a `new(…)` inside another's arguments is: a
// NewValue, made a value of the type of where it goes by it
// (AcceptTypedValue).
const newValueName = ":newValue"

// expandNew rewrites the `new(…)` of the statements' typed places (contextual:
// elsewhere `new` is a name as any): one of a single type written beside it,
// `x T = new(a; k=v)`, is `x T = T(a; k=v)`; one in the arguments of another,
// a NewValue (`:newValue(…)`), made a value of the type of the field or the
// item it is given to. The blocks inside are their own lists (compileStmts).
func (c *Compiler) expandNew(stmts []node.Stmt) error {
	e := &newExpander{c: c}
	for i := range stmts {
		e.walk(reflect.ValueOf(&stmts[i]).Elem())
		if e.err != nil {
			return e.err
		}
	}
	return nil
}

type newExpander struct {
	c   *Compiler
	err error
}

var blockStmtType = reflect.TypeOf((*node.BlockStmt)(nil))

// isNew says x is a call of `new`.
func isNew(x node.Expr) (*node.CallExpr, bool) {
	call, ok := x.(*node.CallExpr)
	if !ok {
		return nil, false
	}
	id, ok := call.Func.(*node.IdentExpr)
	return call, ok && id.Name == NewName
}

// typed rewrites the value of a place typed ti: a `new(…)` of its type.
func (e *newExpander) typed(ti *node.TypedIdentExpr, value *node.Expr) {
	if ti == nil || value == nil || *value == nil {
		return
	}
	call, ok := isNew(*value)
	if !ok {
		return
	}
	switch len(ti.Type) {
	case 0:
		e.err = e.c.Errorf(call, "new(…): %s has no type to make", ti.Ident.Name)
		return
	case 1:
	default:
		e.err = e.c.Errorf(call, "new(…): the type of %s is one of several (%s): write the one to make",
			ti.Ident.Name, typesString(ti.Type))
		return
	}
	t := cloneNode(reflect.ValueOf(ti.Type[0].Expr)).Interface().(node.Expr)
	call.Func = t
	e.nested(call)
}

// nested makes the `new(…)` in the arguments of call NewValues.
func (e *newExpander) nested(call *node.CallExpr) {
	mark := func(x node.Expr) {
		if inner, ok := isNew(x); ok {
			inner.Func = &node.IdentExpr{Name: newValueName, NamePos: inner.Func.Pos()}
			e.nested(inner)
		}
	}
	for _, v := range call.Args.Values {
		mark(v)
	}
	for _, v := range call.NamedArgs.Values {
		mark(v)
	}
}

func typesString(ts []*node.TypeExpr) string {
	s := ""
	for i, t := range ts {
		if i > 0 {
			s += "|"
		}
		s += t.String()
	}
	return s
}

// visit rewrites the `new(…)` of n when it is a typed place.
func (e *newExpander) visit(n any) {
	switch n := n.(type) {
	case *node.ClassFieldExpr:
		e.typed(n.Name, &n.Value)
	case *node.NamedParamSpec:
		e.typed(n.Ident, &n.Value)
	case *node.NamedArgsList:
		for i := range n.Names {
			if i < len(n.Values) {
				e.typed(n.Names[i], &n.Values[i])
			}
		}
	case *node.ValueSpec:
		for i := range n.Idents {
			if t := n.TypedAt(i); t != nil && i < len(n.Values) {
				e.typed(t, &n.Values[i])
			}
		}
	}
}

func (e *newExpander) walk(v reflect.Value) {
	if e.err != nil {
		return
	}
	switch v.Kind() {
	case reflect.Interface:
		if !v.IsNil() {
			e.walk(v.Elem())
		}
	case reflect.Ptr:
		if v.IsNil() || v.Elem().Kind() != reflect.Struct {
			return
		}
		if v.Type() == blockStmtType {
			return // a block: its own list
		}
		e.walk(v.Elem())
	case reflect.Struct:
		if v.CanAddr() {
			// a typed place — by pointer, or a struct held by value
			// (FuncParams.NamedArgs) —: its value
			e.visit(v.Addr().Interface())
			if e.err != nil {
				return
			}
		}
		t := v.Type()
		for i := 0; i < v.NumField(); i++ {
			if t.Field(i).IsExported() {
				e.walk(v.Field(i))
			}
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			e.walk(v.Index(i))
		}
	}
}

// typedValueName is the builtin a value given to a typed var or const goes
// through: `:typedValue(v, nullable, name, T…)` (AcceptTypedValue).
const typedValueName = ":typedValue"

// typedValueExpr is v made a value of the type of typed:
// `:typedValue(v, nullable, name, T…)`.
func typedValueExpr(v node.Expr, typed *node.TypedIdentExpr) node.Expr {
	call := &node.CallExpr{Func: &node.IdentExpr{Name: typedValueName, NamePos: v.Pos()}}
	call.Args.Values = append(call.Args.Values, v, &node.BoolLit{Value: typed.Nullable, ValuePos: v.Pos()},
		&node.StrLit{Literal: strconv.Quote(typed.Ident.Name), ValuePos: v.Pos()})
	for _, t := range typed.Type {
		call.Args.Values = append(call.Args.Values, cloneNode(reflect.ValueOf(t.Expr)).Interface().(node.Expr))
	}
	return call
}
