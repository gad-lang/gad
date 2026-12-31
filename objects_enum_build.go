package gad

import (
	"fmt"
	"math/bits"
	"slices"
	"sort"
	"strings"

	"github.com/gad-lang/gad/runehelper"
	"github.com/gad-lang/gad/token"
)

// EnumTail is where the numbering of an enum ends: what the field after a
// `*Parent` goes on from. Derived from the last member when the enum was not
// built from its declaration (one built in Go with AddValue).
type EnumTail struct {
	Set      bool
	Value    int64 // the last value, a `_` included
	Unsigned bool  // it is a uint
	Bit      bool  // under `bit`
	BitPos   int   // the next bit, under `bit`
}

// tail is where the numbering of e ends; Set false for an empty enum.
func (e *Enum) tail() EnumTail {
	if e.Tail.Set || len(e.order) == 0 {
		return e.Tail
	}
	n, _ := enumNumOf(e.order[len(e.order)-1].Value)
	return EnumTail{Set: true, Value: n.val, Unsigned: n.unsigned}
}

// enumNum is a member's numeric value: a 64-bit magnitude plus whether it is
// unsigned (uint) or signed (int).
type enumNum struct {
	val      int64
	unsigned bool
}

func (n enumNum) object() Object {
	if n.unsigned {
		return Uint(uint64(n.val))
	}
	return Int(n.val)
}

// key is the value of n, the same for an int and a uint that are equal.
func (n enumNum) key() enumNum {
	return enumNum{val: n.val, unsigned: n.unsigned && n.val < 0}
}

func (n enumNum) less(o enumNum) bool {
	a, b := n.key(), o.key()
	if a.unsigned != b.unsigned {
		return b.unsigned // a uint past the greatest int is the greater
	}
	return a.val < b.val
}

func enumNumOf(o Object) (enumNum, bool) {
	switch v := o.(type) {
	case Int:
		return enumNum{val: int64(v)}, true
	case Uint:
		return enumNum{val: int64(v), unsigned: true}, true
	}
	return enumNum{}, false
}

// The kinds of an item of an enum body (enumStep).
const (
	enumStepField  = "f"
	enumStepParent = "p"
	enumStepSpread = "s"
)

// enumStep is one item of an enum body as the builder takes it.
type enumStep struct {
	kind string
	src  string // as written, for the errors: `*A`, `**expr`

	// a field
	name  string // "" or "_": it advances the value, no member
	bit   bool
	sign  token.Token
	value Object // its written value (enumEval); nil: the next one
	meta  KeyValueArray

	// a parent (an enum or an array of them), or a spread's items
	from Object
}

// enumOrigin is where a member of the enum being built comes from.
type enumOrigin struct {
	name    string
	src     string // "" for a field of the body
	step    int
	written bool // a field of the body with a written value
}

func (o enumOrigin) String() string {
	if o.src == "" {
		return fmt.Sprintf("%q", o.name)
	}
	return fmt.Sprintf("%q (%s)", o.name, o.src)
}

// enumBuilder computes the members of an enum, item by item, for the compiler
// (buildEnum) and at run time (EnumBuildFunc).
//
// Values are assigned left to right. Without an explicit `= expr`, a field's
// value is the previous magnitude + 1 (or 1 for the first field); under `bit`
// it is 1<<n for the n-th bit field. A `+`/`-` prefix makes a field signed and
// sets the running sign (a sign or a signed value propagates to later defaulted
// fields); an explicit value's type (int/uint) likewise propagates. A `_` field
// advances the running value but is not added to the enum. A field after a
// `*Parent` goes on from where the parent ends.
type enumBuilder struct {
	enum    *Enum
	tail    EnumTail
	vals    map[string]enumNum
	origins map[string]enumOrigin
	byValue map[enumNum][]enumOrigin
	step    int
	parents int // the items of the arrays of parents (enumParentsMax)
}

func newEnumBuilder(enum *Enum) *enumBuilder {
	return &enumBuilder{
		enum:    enum,
		tail:    EnumTail{Unsigned: true},
		vals:    map[string]enumNum{},
		origins: map[string]enumOrigin{},
		byValue: map[enumNum][]enumOrigin{},
	}
}

func (b *enumBuilder) errorf(format string, args ...any) error {
	name := "enum"
	if b.enum.EnumName != "" {
		name += " " + b.enum.EnumName
	}
	return ErrType.NewError(name + ": " + fmt.Sprintf(format, args...))
}

// add runs one item of the body.
func (b *enumBuilder) add(s enumStep) error {
	b.step++
	switch s.kind {
	case enumStepParent:
		return b.addParents(s, s.from)
	case enumStepSpread:
		return b.addItems(s)
	}
	return b.addField(s)
}

// finish is the enum built.
func (b *enumBuilder) finish() *Enum {
	b.enum.Tail = b.tail
	return b.enum
}

func (b *enumBuilder) addField(s enumStep) error {
	if s.bit {
		b.tail.Bit = true
	}
	var n enumNum
	if s.value != nil {
		var err error
		if n, err = b.eval(s.value); err != nil {
			return err
		}
		n.unsigned = n.unsigned && n.val >= 0 // `^1u` is an int
		switch s.sign {
		case token.Sub:
			n = enumNum{val: -absI(n.val)}
		case token.Add:
			n = enumNum{val: absI(n.val)}
		}
	} else {
		n = b.next(s.sign)
	}
	b.follow(n)
	if s.name == "" || s.name == "_" {
		return nil
	}
	return b.member(enumOrigin{name: s.name, step: b.step, written: s.value != nil}, n, s.meta)
}

// next is the value of a member without one.
func (b *enumBuilder) next(sign token.Token) enumNum {
	negative := b.tail.Set && !b.tail.Unsigned && b.tail.Value < 0
	switch sign {
	case token.Sub:
		negative = true
	case token.Add:
		negative = false
	}
	mag := int64(1)
	if b.tail.Bit {
		mag = int64(1) << uint(b.tail.BitPos)
		b.tail.BitPos++
	} else if b.tail.Set {
		mag = b.tail.Value + 1
		if b.tail.Value < 0 && !b.tail.Unsigned {
			mag = -b.tail.Value + 1
		}
	}
	if negative {
		return enumNum{val: -mag}
	}
	return enumNum{val: mag, unsigned: b.tail.Unsigned && sign == token.Illegal}
}

// follow makes n the value the next one goes on from.
func (b *enumBuilder) follow(n enumNum) {
	b.tail.Set, b.tail.Value, b.tail.Unsigned = true, n.val, n.unsigned
}

// skipBit leaves the bit of an inherited or a given value out of the ones to
// come: the next bit is past it.
func (b *enumBuilder) skipBit(n enumNum) {
	if u := uint64(n.val); (n.val > 0 || n.unsigned) && u&(u-1) == 0 && u != 0 {
		if pos := bits.TrailingZeros64(u) + 1; pos > b.tail.BitPos {
			b.tail.BitPos = pos
		}
	}
}

// member adds a member, its name and value checked against the ones before.
func (b *enumBuilder) member(o enumOrigin, n enumNum, meta KeyValueArray) error {
	if prev, dup := b.origins[o.name]; dup {
		if prev.src == "" && o.src == "" {
			return b.errorf("duplicated member %q", o.name)
		}
		return b.errorf("%s is already a member%s", o, prev.where())
	}
	key := n.key()
	if !o.written {
		for _, prev := range b.byValue[key] {
			// a value may be given again by a field that writes it, or within
			// the body, or within one parent, as it is there
			if prev.written || o.src == "" && prev.src == "" || o.step == prev.step && !o.given() {
				continue
			}
			return b.errorf("value %s of %s is already %s", n.object().ToString(), o, prev)
		}
	}
	b.origins[o.name] = o
	b.byValue[key] = append(b.byValue[key], o)
	b.vals[o.name] = n
	b.enum.AddValue(o.name, n.object())
	b.enum.Values[o.name].Meta = meta
	return nil
}

// given reports whether the member is one of a `**Expr`.
func (o enumOrigin) given() bool { return strings.HasPrefix(o.src, "**") }

// where is the origin of a member as an error adds it: " (*A)", or "".
func (o enumOrigin) where() string {
	if o.src == "" {
		return ""
	}
	return " (" + o.src + ")"
}

// enumParentsMax is how many items the arrays of the `*Parent`s of an enum may
// have in all, those inside others too: one that has itself never ends.
const enumParentsMax = 10_000

// addParents adds the members of `*Parent`: an enum, or an array of them.
func (b *enumBuilder) addParents(s enumStep, from Object) error {
	switch p := from.(type) {
	case *Enum:
		return b.addParent(s, p)
	case Array:
		for _, v := range p {
			// each a parent of its own: two of a list may not share a value
			b.step++
			if b.parents++; b.parents > enumParentsMax {
				return b.errorf("%s: more than %d parents (an array that has itself?)", s.src, enumParentsMax)
			}
			if err := b.addParents(s, v); err != nil {
				return err
			}
		}
		return nil
	}
	return b.errorf("%s: an enum or an array of enums, not %s", s.src, enumTypeName(from))
}

func (b *enumBuilder) addParent(s enumStep, p *Enum) error {
	src := s.src
	if p.EnumName != "" {
		src = "*" + p.EnumName
	}
	if slices.Contains(b.enum.Parents, p) {
		b.follows(p)
		return nil // its members are in
	}
	// a parent only once its members are in: until then a name of the body is
	// not one inherited from it (root)
	defer func() { b.enum.Parents = append(b.enum.Parents, p) }()
	for _, m := range p.order {
		if have := b.enum.Values[m.Name]; have != nil && have.root() == m.root() {
			continue // the same member, by another parent
		}
		n, ok := enumNumOf(m.Value)
		if !ok {
			return b.errorf("%s: the value of %q is a %s, not an int or a uint", src, m.Name, enumTypeName(m.Value))
		}
		if err := b.member(enumOrigin{name: m.Name, src: src, step: b.step}, n, m.Meta); err != nil {
			return err
		}
		b.skipBit(n)
	}
	b.follows(p)
	return nil
}

// follows makes the next value go on from where p ends.
func (b *enumBuilder) follows(p *Enum) {
	if t := p.tail(); t.Set {
		t.Bit = t.Bit || b.tail.Bit
		t.BitPos = max(t.BitPos, b.tail.BitPos)
		b.tail = t
	}
}

// root is the member e was inherited from, as the enum that declares it has
// it; e itself when its enum declares it.
func (e *EnumValue) root() *EnumValue {
	for _, p := range e.Enum.Parents {
		if m := p.Values[e.Name]; m != nil {
			return m.root()
		}
	}
	return e
}

// enumItem is one member a `**Expr` gives.
type enumItem struct {
	name  string
	value *enumNum // nil: the next one
	meta  KeyValueArray
}

// addItems adds the members of `**Expr`: a dict — by their values, then by
// their names — or a key-value array, in its order.
func (b *enumBuilder) addItems(s enumStep) error {
	if IsNil(s.from) {
		return nil
	}
	var (
		items  []enumItem
		isDict bool
	)
	switch v := s.from.(type) {
	case Dict:
		isDict = true
	case KeyValueArray:
	case *Enum:
		return b.errorf("%s: an enum is spread with `*`, not `**`", s.src)
	default:
		return b.errorf("%s: a dict or a key-value array of members, not %s", s.src, enumTypeName(v))
	}
	for _, kv := range spreadItems(s.from) {
		it, err := b.item(s.src, kv, isDict)
		if err != nil {
			return err
		}
		items = append(items, it)
	}
	if isDict {
		sort.SliceStable(items, func(i, j int) bool { // by name already
			return items[i].value.less(*items[j].value)
		})
	}
	for _, it := range items {
		var n enumNum
		if it.value != nil {
			n = *it.value
			b.skipBit(n)
		} else {
			n = b.next(token.Illegal)
		}
		b.follow(n)
		if err := b.member(enumOrigin{name: it.name, src: s.src, step: b.step}, n, it.meta); err != nil {
			return err
		}
	}
	return nil
}

// item reads one entry of a `**Expr`: a value, a spec `{value, meta}`, or — in
// a key-value array — the name alone.
func (b *enumBuilder) item(src string, kv *KeyValue, isDict bool) (it enumItem, err error) {
	name, ok := kv.K.(Str)
	it.name = string(name)
	if r := []rune(it.name); !ok || len(r) == 0 || it.name == "_" || !runehelper.IsIdentifierRunes(r) || strings.ContainsRune(it.name, '@') {
		return it, b.errorf("%s: %s is not the name of a member", src, kv.K.ToString())
	}
	value := func(v Object) error {
		n, ok := enumNumOf(v)
		if !ok {
			return b.errorf("%s: the value of %q is an int or a uint, not %s", src, it.name, enumTypeName(v))
		}
		it.value = &n
		return nil
	}
	switch v := kv.V.(type) {
	case Flag:
		if isDict {
			return it, value(v)
		}
	case Dict, KeyValueArray:
		for _, f := range spreadItems(v) {
			switch f.K.ToString() {
			case "value":
				err = value(f.V)
			case "meta":
				var ok bool
				if it.meta, ok = specMeta(f.V); !ok {
					err = b.errorf("%s: the meta of %q is a dict or a key-value array, not %s", src, it.name, enumTypeName(f.V))
				}
			default:
				err = b.errorf("%s: no %q in the spec of %q (value, meta)", src, f.K.ToString(), it.name)
			}
			if err != nil {
				return
			}
		}
		if isDict && it.value == nil {
			return it, b.errorf("%s: %q has no value: the members of a dict have no order, and so no next value (use `(; …)`)", src, it.name)
		}
	default:
		return it, value(v)
	}
	return
}

// specMeta reads the metadata a `**Expr` gives a member: a key-value array, in
// its order; a dict, by its keys, sorted; nil, none. False for anything else.
func specMeta(v Object) (KeyValueArray, bool) {
	if IsNil(v) {
		return nil, true
	}
	kva := spreadItems(v)
	return kva, kva != nil
}

func enumTypeName(v Object) string {
	if v == nil {
		return Nil.Type().Name()
	}
	return v.Type().Name()
}

// --- written values ---

// eval is the value of a written expression as the compiler lowers it
// (enumValueTree): an int or a uint, a Str — the name of a member before — or
// an operation, `[op, x]` or `[op, x, y]`.
func (b *enumBuilder) eval(v Object) (enumNum, error) {
	switch t := v.(type) {
	case Str:
		if n, ok := b.vals[string(t)]; ok {
			return n, nil
		}
		return enumNum{}, b.errorf("enum value references unknown field %q", string(t))
	case Array:
		x, err := b.eval(t[1])
		if err != nil {
			return enumNum{}, err
		}
		op := t[0].ToString()
		if len(t) == 2 {
			switch op {
			case "-":
				return enumNum{val: -x.val}, nil
			case "+":
				return enumNum{val: x.val}, nil
			}
			return enumNum{val: ^x.val, unsigned: x.unsigned}, nil // "^"
		}
		y, err := b.eval(t[2])
		if err != nil {
			return enumNum{}, err
		}
		u := x.unsigned && y.unsigned
		switch op {
		case "+":
			return enumNum{x.val + y.val, u}, nil
		case "-":
			return enumNum{x.val - y.val, u}, nil
		case "*":
			return enumNum{x.val * y.val, u}, nil
		case "/", "%":
			if y.val == 0 {
				return enumNum{}, b.errorf("enum value division by zero")
			}
			if op == "/" {
				return enumNum{x.val / y.val, u}, nil
			}
			return enumNum{x.val % y.val, u}, nil
		case "|":
			return enumNum{x.val | y.val, u}, nil
		case "&":
			return enumNum{x.val & y.val, u}, nil
		case "^":
			return enumNum{x.val ^ y.val, u}, nil
		case "<<":
			return enumNum{x.val << uint(y.val), u}, nil
		case ">>":
			return enumNum{x.val >> uint(y.val), u}, nil
		}
	default:
		if n, ok := enumNumOf(v); ok {
			return n, nil
		}
	}
	return enumNum{}, b.errorf("invalid enum value %s", v.ToString())
}

func absI(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// --- at run time ---

// enumRecipe is the body of an enum built where it is declared, as the
// constant EnumBuildFunc runs: an array of items, `[kind, src]` for the ones
// whose value is an argument, `["f", name, flags, value, meta]` for a field.
func enumRecipe(steps []enumStep) Array {
	out := make(Array, len(steps))
	for i, s := range steps {
		if s.kind != enumStepField {
			out[i] = Array{Str(s.kind), Str(s.src)}
			continue
		}
		flags := ""
		if s.bit {
			flags = "b"
		}
		switch s.sign {
		case token.Add:
			flags += "+"
		case token.Sub:
			flags += "-"
		}
		value, meta := s.value, Object(Nil)
		if value == nil {
			value = Nil
		}
		if s.meta != nil {
			meta = s.meta
		}
		out[i] = Array{Str(enumStepField), Str(s.name), Str(flags), value, meta}
	}
	return out
}

// EnumBuildFunc is the `:enumBuild(enum, recipe, value…)` builtin an enum whose
// members are known only where it is declared compiles to: a `*Parent` that is
// no enum of the module, a `**Expr` that is no constant. enum has its name,
// module and metadata; recipe, its items (enumRecipe); each value, what the
// next `*` or `**` item gives. The enum is a new one each time.
func EnumBuildFunc(c Call) (Object, error) {
	if err := c.Args.CheckMinLen(2); err != nil {
		return nil, err
	}
	src, ok := c.Args.Get(0).(*Enum)
	if !ok {
		return nil, NewArgumentTypeError("1st (enum)", "enum", c.Args.Get(0).Type().Name())
	}
	recipe, ok := c.Args.Get(1).(Array)
	if !ok {
		return nil, NewArgumentTypeError("2nd (recipe)", "array", c.Args.Get(1).Type().Name())
	}
	e := NewEnum(src.EnumName, src.Module)
	e.Meta = src.Meta
	b := newEnumBuilder(e)
	arg := 2
	for _, r := range recipe {
		it, _ := r.(Array)
		if len(it) < 2 {
			return nil, b.errorf("invalid item %s", r.ToString())
		}
		s := enumStep{kind: it[0].ToString()}
		if s.kind != enumStepField {
			s.src, s.from = it[1].ToString(), c.Args.Get(arg)
			arg++
		} else {
			if len(it) != 5 {
				return nil, b.errorf("invalid item %s", r.ToString())
			}
			s.name = it[1].ToString()
			flags := it[2].ToString()
			s.bit = strings.Contains(flags, "b")
			switch {
			case strings.Contains(flags, "+"):
				s.sign = token.Add
			case strings.Contains(flags, "-"):
				s.sign = token.Sub
			}
			if !IsNil(it[3]) {
				s.value = it[3]
			}
			s.meta, _ = it[4].(KeyValueArray)
		}
		if err := b.add(s); err != nil {
			return nil, err
		}
	}
	return b.finish(), nil
}
