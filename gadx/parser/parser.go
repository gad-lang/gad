package parser

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"

	gadparser "github.com/gad-lang/gad/parser"
	gnode "github.com/gad-lang/gad/parser/node"
	"github.com/gad-lang/gad/parser/source"
	"github.com/gad-lang/gad/token"

	gadxnode "github.com/gad-lang/gad/gadx/node"
	gadxtoken "github.com/gad-lang/gad/gadx/token"
)

type bailout struct{}

// Parser parses gadx template source into AST nodes.
type Parser struct {
	file      *source.File
	Errors    gadparser.ErrorList
	scanner   *scanner
	Token     gadparser.PToken
	PrevToken gadparser.PToken
	comps     []*gadxnode.CompDecl
	compStack []*gadxnode.CompDecl
	// pendingDoc holds a `/** … */` doc comment awaiting the next statement: it
	// attaches to an immediately following @comp/@func, otherwise it is flushed
	// as a file-level comment (a blank line or any other statement breaks it).
	pendingDoc *gadxnode.CommentStmt
	// rawText counts the `@raw_text` blocks being parsed. Inside one, a body
	// line is kept exactly as written: its braces are content, not an
	// interpolation, and only the whole block knows where `#{= … }#` starts.
	rawText int
	// tolerant goes on past an error (ParseFileTolerant): the statements read,
	// the errors beside them.
	tolerant bool
}

// NewParser creates a new Parser for the given source file.
func NewParser(file *source.File) *Parser {
	p := &Parser{
		file:    file,
		scanner: newScanner(file, bytes.NewReader(file.Data.Bytes())),
	}
	p.Next()
	return p
}

// Next advances the scanner and stores the current and previous tokens.
func (p *Parser) Next() {
	p.PrevToken = p.Token
	p.Token = p.scanner.Scan()
}

// expect checks the current token against the given kinds. If exactly one kind
// is provided and the token matches, it advances to the next token. If multiple
// kinds are provided, it checks without advancing. If no kind matches, it panics.
func (p *Parser) expect(kinds ...token.Token) {
	for _, kind := range kinds {
		if p.Token.Token == kind {
			if len(kinds) == 1 {
				p.Next()
			}
			return
		}
	}
	p.Error(p.Token.Pos, fmt.Sprintf("expected %v, got %s (%s)", kinds, gadxtoken.String(p.Token.Token), p.Token.Literal))
}

func (p *Parser) Error(pos source.Pos, msg string) {
	filePos := source.MustFilePosition(p.file, pos)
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

// errorAt reports err, the error of a Gad fragment parsed at its own offset
// (parseGadAt): each at its position in the file — the fragment's nodes are
// in the file's coordinates —, else at pos.
// tokenWords are the names of gad's tokens of an interpolation in its
// messages, as the template writes them.
var tokenWords = strings.NewReplacer("'MIXEDVALUESTART'", "'{='", "'MIXEDVALUEEND'", "'}'",
	"'MIXEDCODESTART'", "'{'", "'MIXEDCODEEND'", "'}'")

func (p *Parser) errorAt(pos source.Pos, err error) {
	var list gadparser.ErrorList
	if errors.As(err, &list) && len(list) > 0 {
		for _, e := range list {
			at := pos
			if e.Pos.File != nil {
				at = e.Pos.Pos()
			}
			p.Error(at, tokenWords.Replace(e.Msg))
		}
		return
	}
	p.Error(pos, tokenWords.Replace(err.Error()))
}

// currentComp returns the component at the top of the comp stack, or nil.
func (p *Parser) currentComp() *gadxnode.CompDecl {
	if len(p.compStack) == 0 {
		return nil
	}
	return p.compStack[len(p.compStack)-1]
}

// ParseFile parses the entire gadx source file into a File AST node.
func (p *Parser) ParseFile() (f *gadxnode.File, err error) {
	file := &gadxnode.File{
		InputFile: p.scanner.SourceFile(),
	}
	defer func() {
		if e := recover(); e != nil {
			if _, ok := e.(bailout); !ok {
				panic(e)
			}
			// too many errors: of a tolerant parse, what was read
			if p.tolerant {
				file.Comps = p.comps
				f = file
			}
		}

		p.Errors.Sort()
		err = p.Errors.Err()
	}()

	for p.Token.Token != gadxtoken.EOF && p.Token.Token != token.Illegal {
		stmt := p.parseStmt()

		if p.Errors.Len() > 0 && !p.tolerant {
			return nil, p.Errors.Err()
		}

		if stmt != nil {
			file.Stmts = append(file.Stmts, stmt)
		}
	}
	// A doc comment held at the end of the file (see pendingDoc) has nothing to
	// attach to: keep it as a file-level comment — e.g. a trailing `/*** … ***/`
	// root comment — instead of dropping it.
	if p.pendingDoc != nil {
		file.Stmts = append(file.Stmts, p.pendingDoc)
		p.pendingDoc = nil
	}

	file.Comps = p.comps
	return file, nil
}

// ParseFileTolerant is ParseFile that goes on past an error — the tools of
// an editor (completion, symbols) on a file being written —: the statements
// read (one in error as far as it was read) and the errors.
func (p *Parser) ParseFileTolerant() (*gadxnode.File, error) {
	p.tolerant = true
	return p.ParseFile()
}

// =============================================================================
// Statement parsing
// =============================================================================

// parseStmt dispatches to the appropriate parse function based on the current token.
func (p *Parser) parseStmt() gnode.Stmt {
	// A held doc comment (see pendingDoc) attaches only to an immediately
	// following documentable declaration. Anything else — a blank line, another
	// statement, EOF — breaks the attachment, so flush it as a file-level comment.
	if p.pendingDoc != nil && !isDocTarget(p.Token.Token) {
		c := p.pendingDoc
		p.pendingDoc = nil
		return c
	}

	switch p.Token.Token {
	case gadxtoken.Doctype:
		return p.parseDoctype()
	case gadxtoken.Comment:
		c := p.parseComment()
		// Hold a doc comment for the next statement; it attaches to a following
		// @comp/@func or is flushed above. Non-doc comments pass through.
		if c.Doc {
			p.pendingDoc = c
			return nil
		}
		return c
	case gadxtoken.Text:
		return p.parseText()
	case gadxtoken.TextBlock:
		return p.parseTextBlock()
	case gadxtoken.RawText:
		return p.parseRawTextBlock()
	case gadxtoken.OutputCheck:
		return p.parseOutputCheck()
	case gadxtoken.Para:
		return p.parseParaBlock()
	case gadxtoken.Md:
		return p.parseMdBlock()
	case gadxtoken.Test:
		return p.parseTest()
	case gadxtoken.Example:
		return p.parseExample()
	case gadxtoken.Call:
		return p.parseCall()
	case gadxtoken.HTML:
		return p.parseHTML()
	case gadxtoken.Tag:
		return p.parseTag()
	case gadxtoken.ID, gadxtoken.ClassName, gadxtoken.Attribute:
		return p.parseTag()
	case gadxtoken.If:
		return p.parseIf()
	case gadxtoken.ElseIf, gadxtoken.Else:
		p.Error(p.Token.Pos, fmt.Sprintf("unexpected %s without matching @if", gadxtoken.String(p.Token.Token)))
		p.Next()
		return nil
	case gadxtoken.For:
		return p.parseFor()
	case gadxtoken.Assignment:
		return p.parseAssignment()
	case gadxtoken.Code:
		return p.parseCode()
	case gadxtoken.ImportModule:
		return p.parseImportModule()
	case gadxtoken.Include:
		return p.parseInclude()
	case gadxtoken.Global:
		return p.parseGlobal()
	case gadxtoken.Param:
		doc := p.takeDoc()
		d := p.parseParam()
		if d != nil {
			d.Doc = doc
		}
		return d
	case gadxtoken.Var:
		doc := p.takeDoc()
		d := p.parseVar()
		if d != nil {
			d.Doc = doc
		}
		return d
	case gadxtoken.Const:
		doc := p.takeDoc()
		d := p.parseConst()
		if d != nil {
			d.Doc = doc
		}
		return d
	case gadxtoken.Enum:
		doc := p.takeDoc()
		d := p.parseEnum()
		if d != nil {
			d.Doc = doc
		}
		return d
	case gadxtoken.Class:
		doc := p.takeDoc()
		d := p.parseClass()
		if d != nil {
			d.Doc = doc
		}
		return d
	case gadxtoken.Func:
		// Take the held doc before parsing the body so nested body statements do
		// not see (and flush) it.
		doc := p.takeDoc()
		d := p.parseFunc()
		if d != nil {
			d.Doc = doc
		}
		return d
	case gadxtoken.Comp:
		doc := p.takeDoc()
		d := p.parseComp()
		if d != nil {
			d.Doc = doc
		}
		return d
	case gadxtoken.Slot:
		return p.parseSlot()
	case gadxtoken.SlotPass:
		return p.parseSlotPass()
	case gadxtoken.Wrap:
		return p.parseWrap()
	case gadxtoken.CompCall:
		return p.parseCompCall()
	case gadxtoken.Match:
		return p.parseMatch()
	case gadxtoken.Case:
		p.Error(p.Token.Pos, fmt.Sprintf("unexpected %s without matching @match", gadxtoken.String(p.Token.Token)))
		p.Next()
		return nil
	case gadxtoken.Export:
		doc := p.takeDoc()
		d := p.parseExport()
		if d != nil {
			d.Doc = doc
		}
		return d
	case gadxtoken.Blank:
		p.Next()
		return nil
	case gadxtoken.Outdent, gadxtoken.EOF:
		return nil
	default:
		p.Error(p.Token.Pos, fmt.Sprintf("unexpected token: %s (%s)", gadxtoken.String(p.Token.Token), p.Token.Literal))
		p.Next()
		return nil
	}
}

// parseBlock parses an indented block of statements. It expects the current
// token to be Indent, consumes statements until Outdent, and returns them.
func (p *Parser) parseBlock(parent gnode.Stmt) gnode.Stmts {
	p.expect(gadxtoken.Indent)

	var stmts gnode.Stmts
	for p.Token.Token != gadxtoken.Outdent && p.Token.Token != gadxtoken.EOF {
		stmt := p.parseStmt()
		if stmt != nil {
			stmts = append(stmts, stmt)
		}
	}

	p.expect(gadxtoken.Outdent)
	return stmts
}

// =============================================================================
// Parse functions for specific constructs
// =============================================================================

func (p *Parser) parseDoctype() *gadxnode.DoctypeStmt {
	tok := p.Token
	p.expect(gadxtoken.Doctype)

	value := stringData(tok, "value", "html")
	d := &gadxnode.DoctypeStmt{
		NodePos: tok.Pos,
		NodeEnd: tok.Pos + source.Pos(len(tok.Literal)),
		Value:   value,
	}
	return d
}

// isDocTarget reports whether a doc comment may attach to a statement starting
// with tok: the documentable declarations (@comp, @func, @param, @var, @const,
// @enum).
func isDocTarget(tok token.Token) bool {
	switch tok {
	case gadxtoken.Comp, gadxtoken.Func, gadxtoken.Param,
		gadxtoken.Var, gadxtoken.Const, gadxtoken.Enum, gadxtoken.Class, gadxtoken.Export:
		return true
	}
	return false
}

// takeDoc returns the text of the pending doc comment (see pendingDoc) and
// clears it, or "" when none is pending.
func (p *Parser) takeDoc() string {
	if p.pendingDoc == nil {
		return ""
	}
	text := p.pendingDoc.Text
	p.pendingDoc = nil
	return text
}

func (p *Parser) parseComment() *gadxnode.CommentStmt {
	tok := p.Token
	p.expect(gadxtoken.Comment)

	text := stringData(tok, "value", "")

	c := &gadxnode.CommentStmt{
		NodePos: tok.Pos,
		NodeEnd: tok.Pos + source.Pos(len(tok.Literal)),
		Text:    text,
		Block:   stringData(tok, "block", "") == "true",
		Doc:     stringData(tok, "doc", "") == "true",
		Root:    strings.HasPrefix(strings.TrimSpace(tok.Literal), "/***"),
	}

	if p.Token.Token == gadxtoken.Indent {
		c.Body = p.parseBlock(c)
		if len(c.Body) > 0 {
			c.NodeEnd = c.Body[len(c.Body)-1].End()
		}
	}

	return c
}

func (p *Parser) parseText() *gadxnode.TextStmt {
	tok := p.Token
	p.expect(gadxtoken.Text)

	content := stringData(tok, "value", "")

	t := &gadxnode.TextStmt{
		NodePos: tok.Pos,
		NodeEnd: tok.Pos + source.Pos(len(tok.Literal)),
	}

	if content != "" && p.rawText > 0 {
		// Verbatim: the block reads the run itself, by the raw rules.
		t.Stmts = gnode.Stmts{gnode.SMixedText(tok.Pos, content)}
		return t
	}

	if content != "" {
		base := noBase
		if positions, ok := tokenValuePos(tok); ok && len(positions) > 0 {
			base = positions[0]
		}
		// `@text`/`@p`/`@md` body lines are scanned in "raw" mode: keep their
		// whitespace verbatim (indentation is significant content). Normal text is
		// trimmed as before.
		parse := parseTextGadAt
		if stringData(tok, "mode", "") == "raw" {
			parse = parseTextGadRawAt
		}
		// an expression that is no gad (`{= 1 + }`) is an error, never text
		// dropped
		stmts, err := parse(content, base)
		if err != nil {
			p.errorAt(tok.Pos, err)
			return t
		}
		t.Stmts = stmts
	}

	return t
}

// parseTextBlock parses a `@text` directive and its indented body. Every body
// line was scanned as a literal Text token (see the scanner's force-text mode),
// so the block's content is verbatim text with `{ … }` interpolation preserved.
func (p *Parser) parseTextBlock() *gadxnode.TextBlockStmt {
	tok := p.Token
	p.expect(gadxtoken.TextBlock)

	pipe, _ := tok.Get("pipe").(bool)
	fold, _ := tok.Get("fold").(bool)
	tb := &gadxnode.TextBlockStmt{
		NodePos: tok.Pos,
		NodeEnd: tok.Pos + source.Pos(len(tok.Literal)),
		Pipe:    pipe,
		Fold:    fold,
	}
	if p.Token.Token == gadxtoken.Indent {
		tb.Body = p.parseBlock(tb)
		if len(tb.Body) > 0 {
			tb.NodeEnd = tb.Body[len(tb.Body)-1].End()
		}
	}
	return tb
}

// parseRawTextBlock parses a `@raw_text` directive and its indented body. The
// body lines were scanned verbatim (force-text mode), so this joins them, drops
// the indentation the block itself introduces — keeping the indentation inside
// it, which is content — and reads the result by the raw rules: braces literal,
// `#{= … }#` the interpolation.
func (p *Parser) parseRawTextBlock() *gadxnode.RawTextBlockStmt {
	tok := p.Token
	p.expect(gadxtoken.RawText)

	rt := &gadxnode.RawTextBlockStmt{
		NodePos: tok.Pos,
		NodeEnd: tok.Pos + source.Pos(len(tok.Literal)),
	}
	if p.Token.Token != gadxtoken.Indent {
		return rt
	}

	base := noBase
	p.rawText++
	body := p.parseBlock(rt)
	p.rawText--
	for _, stmt := range body {
		ts, ok := stmt.(*gadxnode.TextStmt)
		if !ok {
			continue
		}
		if base == noBase {
			base = ts.Pos()
		}
		rt.Lines = append(rt.Lines, rawLineText(ts))
		rt.NodeEnd = ts.End()
	}

	text := dedent(rt.Lines)
	rt.Lines = strings.Split(text, "\n")
	if base == noBase {
		base = rt.NodePos
	}
	rt.Body = rawTextStmts(text, base, p.expr)
	return rt
}

// parseOutputCheck parses an output check (issue #22): `<<< text`, or `<<<`
// and the lines indented under it, dedented.
func (p *Parser) parseOutputCheck() *gadxnode.OutputCheckStmt {
	tok := p.Token
	p.expect(gadxtoken.OutputCheck)
	oc := &gadxnode.OutputCheckStmt{
		NodePos: tok.Pos,
		NodeEnd: tok.Pos + source.Pos(len(tok.Literal)),
	}
	if !tok.Flag("multi") {
		oc.Text = gnode.UnescapeOutputCheck(stringData(tok, "value", ""))
		return oc
	}
	oc.Multi = true
	if p.Token.Token != gadxtoken.Indent {
		return oc
	}
	p.rawText++
	body := p.parseBlock(oc)
	p.rawText--
	var lines []string
	for _, stmt := range body {
		if ts, ok := stmt.(*gadxnode.TextStmt); ok {
			lines = append(lines, rawLineText(ts))
			oc.NodeEnd = ts.End()
		}
	}
	oc.Text = dedent(lines)
	return oc
}

// parseRawTagBody reads the indented body of a `script` or `style` written in
// tag syntax, by the same rules as `@raw_text`: the lines are content, so they
// are taken verbatim — braces literal, `#{= … }#` the interpolation — minus the
// indentation the block itself introduces, which is what the tag's own depth
// put there. The indentation *inside* the body is content and is kept, so a
// nested CSS rule or JS block stays nested.
func (p *Parser) parseRawTagBody(tag *gadxnode.TagStmt) gnode.Stmts {
	base := noBase
	p.rawText++
	body := p.parseBlock(tag)
	p.rawText--

	var lines []string
	end := tag.NodePos
	for _, stmt := range body {
		ts, ok := stmt.(*gadxnode.TextStmt)
		if !ok {
			continue
		}
		if base == noBase {
			base = ts.Pos()
		}
		lines = append(lines, rawLineText(ts))
		end = ts.End()
	}
	if base == noBase {
		base = tag.NodePos
	}
	stmts := rawTextStmts(dedent(lines), base, p.expr)
	if len(stmts) == 0 {
		return nil
	}
	// One text run, as the HTML region form builds it: the run is the tag's
	// child, and the statements inside it are what writes the content.
	return gnode.Stmts{&gadxnode.TextStmt{NodePos: base, NodeEnd: end, Stmts: stmts}}
}

// rawLineText recovers the source text of one body line, which parseText kept
// verbatim while inside the block.
func rawLineText(ts *gadxnode.TextStmt) string {
	var b strings.Builder
	for _, stmt := range ts.Stmts {
		if mt, ok := stmt.(*gnode.MixedTextStmt); ok {
			b.WriteString(mt.Lit.Value)
		}
	}
	return b.String()
}

// dedent removes the indentation common to every non-blank line, so a block's
// own indentation does not become part of its content while the indentation
// inside it — which is content — is kept.
func dedent(lines []string) string {
	prefix := ""
	first := true
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		lead := l[:len(l)-len(strings.TrimLeft(l, " \t"))]
		if first {
			prefix, first = lead, false
			continue
		}
		n := 0
		for n < len(prefix) && n < len(lead) && prefix[n] == lead[n] {
			n++
		}
		prefix = prefix[:n]
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = strings.TrimPrefix(l, prefix)
	}
	return strings.Join(out, "\n")
}

// parseParaBlock parses a `@p` directive and its indented body, which was
// scanned as literal Text lines (see the scanner's force-text mode). The lowering
// groups the lines into <p> paragraphs on blank-line boundaries.
func (p *Parser) parseParaBlock() *gadxnode.ParaBlockStmt {
	tok := p.Token
	p.expect(gadxtoken.Para)

	pb := &gadxnode.ParaBlockStmt{
		NodePos: tok.Pos,
		NodeEnd: tok.Pos + source.Pos(len(tok.Literal)),
	}
	if p.Token.Token == gadxtoken.Indent {
		pb.Body = p.parseBlock(pb)
		if len(pb.Body) > 0 {
			pb.NodeEnd = pb.Body[len(pb.Body)-1].End()
		}
	}
	return pb
}

// parseMdBlock parses a `@md` directive and its indented body. Body lines are
// literal Markdown text (scanned via the force-text frame), except `@`-prefixed
// lines which are parsed as nested directives. The lowering renders the whole
// block to HTML via goldmark.
func (p *Parser) parseMdBlock() *gadxnode.MdBlockStmt {
	tok := p.Token
	p.expect(gadxtoken.Md)

	mb := &gadxnode.MdBlockStmt{
		NodePos: tok.Pos,
		NodeEnd: tok.Pos + source.Pos(len(tok.Literal)),
	}
	if p.Token.Token == gadxtoken.Indent {
		mb.Body = p.parseBlock(mb)
		if len(mb.Body) > 0 {
			mb.NodeEnd = mb.Body[len(mb.Body)-1].End()
		}
	}
	return mb
}

// parseCall parses a `! callee arg1 arg2 …` fluent call statement into
// `callee(arg1, arg2, …)`. The first space-separated part is the callable
// expression; the rest are arguments. Whitespace inside parentheses, brackets,
// braces or quotes does not split a part.
func (p *Parser) parseCall() *gadxnode.CallLineStmt {
	tok := p.Token
	p.expect(gadxtoken.Call)

	content := stringData(tok, "value", "")
	base := tok.Pos + source.Pos(strings.Index(string(tok.Literal), content))
	st := &gadxnode.CallLineStmt{
		NodePos: tok.Pos,
		NodeEnd: tok.Pos + source.Pos(len(tok.Literal)),
	}
	for i, span := range splitCallParts(content) {
		expr := p.expr(content[span.start:span.end], base+source.Pos(span.start))
		if i == 0 {
			st.Callee = expr
		} else {
			st.Args = append(st.Args, expr)
		}
	}
	return st
}

// splitCallParts splits s into whitespace-separated parts, ignoring whitespace
// inside parentheses, brackets, braces or quotes.
func splitCallParts(s string) []attrSpan {
	var spans []attrSpan
	var (
		paren, bracket, brace int
		quote                 byte
		escaped               bool
		start                 = -1
	)
	flush := func(end int) {
		if start >= 0 {
			spans = append(spans, attrSpan{start, end})
			start = -1
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == quote:
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			if start < 0 {
				start = i
			}
			quote = c
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '[':
			bracket++
		case ']':
			if bracket > 0 {
				bracket--
			}
		case '{':
			brace++
		case '}':
			if brace > 0 {
				brace--
			}
		case ' ', '\t', '\n', '\r':
			if paren == 0 && bracket == 0 && brace == 0 {
				flush(i)
				continue
			}
		}
		if start < 0 && c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			start = i
		}
	}
	flush(len(s))
	return spans
}

// parseTest parses a `@test NAME` block and its indented body. NAME is a bare
// identifier or a quoted string; the body becomes a Gad `test NAME { … }` block.
func (p *Parser) parseTest() *gadxnode.TestDecl {
	tok := p.Token
	p.expect(gadxtoken.Test)

	raw := strings.TrimSpace(stringData(tok, "value", ""))
	name, quoted := raw, false
	if len(raw) >= 2 && strings.HasPrefix(raw, `"`) && strings.HasSuffix(raw, `"`) {
		if unq, err := strconv.Unquote(raw); err == nil {
			name, quoted = unq, true
		}
	}

	td := &gadxnode.TestDecl{
		NodePos: tok.Pos,
		NodeEnd: tok.Pos + source.Pos(len(tok.Literal)),
		Name:    name,
		Quoted:  quoted,
	}
	if p.Token.Token == gadxtoken.Indent {
		td.Body = p.parseBlock(td)
		if len(td.Body) > 0 {
			td.NodeEnd = td.Body[len(td.Body)-1].End()
		}
	}
	return td
}

// parseExample parses an `@example [NAME]` block and its indented body.
func (p *Parser) parseExample() *gadxnode.ExampleDecl {
	tok := p.Token
	p.expect(gadxtoken.Example)
	ed := &gadxnode.ExampleDecl{
		NodePos: tok.Pos,
		NodeEnd: tok.Pos + source.Pos(len(tok.Literal)),
		Name:    strings.TrimSpace(stringData(tok, "value", "")),
	}
	if p.Token.Token == gadxtoken.Indent {
		ed.Body = p.parseBlock(ed)
		if len(ed.Body) > 0 {
			ed.NodeEnd = ed.Body[len(ed.Body)-1].End()
		}
	}
	return ed
}

func (p *Parser) parseHTML() *gadxnode.HTMLStmt {
	tok := p.Token
	p.expect(gadxtoken.HTML)

	raw := stringData(tok, "value", tok.Literal)
	base := posData(tok, "htmlPos")
	if base == noBase {
		base = tok.Pos
	}
	children, subErrs := buildHTMLNodes(raw, base)
	for _, e := range subErrs {
		p.Error(e.pos, e.msg)
	}
	return &gadxnode.HTMLStmt{
		NodePos:  tok.Pos,
		NodeEnd:  tok.Pos + source.Pos(len(tok.Literal)),
		Children: children,
	}
}

func (p *Parser) parseTag() *gadxnode.TagStmt {
	tok := p.Token
	p.expect(gadxtoken.Tag)

	name := stringData(tok, "value", tok.Literal)

	tag := &gadxnode.TagStmt{
		NodePos: tok.Pos,
		Name:    name,
	}

	// Consume inline attributes (id, class, and `[ … ]` attribute groups).
	// A run of `.class` shorthands is folded into the one `class` attribute it
	// describes, so `div.a.b` and `div[class="a b"]` are the same tag and not
	// merely the same page — which is what lets the formatter write one as the
	// other. Classes written out as separate attributes in a group are left
	// alone: they were spelled that way on purpose.
	lastClass := -1
	for p.Token.Token == gadxtoken.ID ||
		p.Token.Token == gadxtoken.ClassName ||
		p.Token.Token == gadxtoken.Attribute {
		if p.Token.Token == gadxtoken.Attribute {
			tok := p.Token
			p.expect(gadxtoken.Attribute)
			tag.Attributes = append(tag.Attributes, p.parseAttributeGroup(tok)...)
			lastClass = -1
			continue
		}
		shorthandClass := p.Token.Token == gadxtoken.ClassName
		attr := p.parseInlineAttribute()
		if attr == nil {
			lastClass = -1
			continue
		}
		if shorthandClass && lastClass >= 0 && mergeInto(tag.Attributes[lastClass], attr) {
			continue
		}
		tag.Attributes = append(tag.Attributes, attr)
		lastClass = -1
		if shorthandClass {
			lastClass = len(tag.Attributes) - 1
		}
	}

	// `(N)` closes the tag's head, after the attributes and before the text.
	if p.Token.Token == gadxtoken.Repeat {
		tok := p.Token
		p.expect(gadxtoken.Repeat)
		base := tok.Pos + 1
		if positions, ok := tokenValuePos(tok); ok && len(positions) > 0 {
			base = positions[0]
		}
		tag.Repeat = p.expr(stringData(tok, "value", ""), base)
	}

	tag.Attributes = hoistID(tag.Attributes)

	tag.SelfClosing = gadxnode.IsSelfClosing(name)

	// A tag's body may be an indented block, inline text, or inline text followed
	// by an indented block (`h2 Text\n    code …` — the leading text and the child
	// tags are all children of the tag). An inline `|` / `|>` (`p |>`) opens a
	// text block right on the tag, equivalent to `p` with an indented `|>` block.
	// A void element has no closing tag and so no children. Taking a following
	// text run as its body swallowed it — the element renders nothing, so the
	// text was simply lost — and left the formatter unable to round-trip the
	// space between two of them.
	if !tag.SelfClosing {
		if p.Token.Token == gadxtoken.TextBlock {
			tag.Body = gnode.Stmts{p.parseTextBlock()}
		} else if p.Token.Token == gadxtoken.Text && p.sameLine(p.PrevToken.Pos+source.Pos(len(p.PrevToken.Literal)), p.Token.Pos) {
			// Only text on the tag's own line is its inline body (`span x`, and
			// `] link` after a wrapped attribute group — hence the comparison
			// against where the token just consumed ends, since an attribute
			// group is one token that may span lines). A `| …` line
			// below is a sibling: reading it as the body moved it inside, which
			// the formatter then wrote back inline, and the file stopped
			// round-tripping.
			tag.Body = gnode.Stmts{p.parseText()}
		}
		if p.Token.Token == gadxtoken.Indent {
			if gadxnode.IsRawText(name) {
				tag.Body = append(tag.Body, p.parseRawTagBody(tag)...)
			} else {
				tag.Body = append(tag.Body, p.parseBlock(tag)...)
			}
		}
	}

	if len(tag.Body) > 0 {
		tag.NodeEnd = tag.Body[len(tag.Body)-1].End()
	} else {
		tag.NodeEnd = tok.Pos + source.Pos(len(tok.Literal))
	}

	return tag
}

// mergeInto appends one shorthand class to the attribute holding the run so
// far, and reports whether it could. Both must be plain literals: a `? cond`
// class is written or not as a unit, so it stands on its own.
func mergeInto(into, class *gadxnode.TagAttribute) bool {
	if into.Condition != nil || class.Condition != nil || class.Spread != nil {
		return false
	}
	prev, ok := into.Value.(*gnode.StrLit)
	if !ok {
		return false
	}
	next, ok := class.Value.(*gnode.StrLit)
	if !ok {
		return false
	}
	into.Value = gnode.Str(prev.Value()+" "+next.Value(), into.Value.Pos())
	return true
}

// hoistID moves a literal `id` to the front of a tag's attributes, which is
// where it is rendered from anyway — `gadx.Tag` writes the id first and the
// class last, whatever order they were given in. Fixing that order here is what
// lets `#id` be written before `.class`: the shorthand and the bracket form
// then describe the same tag, so the formatter can rewrite one as the other
// without touching the compiled template.
func hoistID(attrs []*gadxnode.TagAttribute) []*gadxnode.TagAttribute {
	for i, a := range attrs {
		if i == 0 {
			continue
		}
		if a.Name != "id" || a.Condition != nil || a.Spread != nil {
			continue
		}
		if hasIDBefore(attrs[:i]) {
			// With two of them the last one wins, so moving this one ahead of
			// the other would change which id the tag ends up with.
			return attrs
		}
		if _, ok := a.Value.(*gnode.StrLit); !ok {
			continue
		}
		out := append([]*gadxnode.TagAttribute{a}, attrs[:i]...)
		return append(out, attrs[i+1:]...)
	}
	return attrs
}

// hasIDBefore reports whether an `id` attribute already stands in the list.
func hasIDBefore(attrs []*gadxnode.TagAttribute) bool {
	for _, a := range attrs {
		if a.Name == "id" {
			return true
		}
	}
	return false
}

func (p *Parser) parseInlineAttribute() *gadxnode.TagAttribute {
	tok := p.Token
	switch tok.Token {
	case gadxtoken.ID:
		p.expect(gadxtoken.ID)
		attr := &gadxnode.TagAttribute{
			Name:  "id",
			Value: gnode.Str(stringData(tok, "value", ""), tok.Pos),
		}
		if cond := stringData(tok, "condition", ""); cond != "" {
			attr.Condition = p.expr(cond, valueAt(tok, "condition"))
		}
		return attr
	case gadxtoken.ClassName:
		p.expect(gadxtoken.ClassName)
		attr := &gadxnode.TagAttribute{
			Name:  "class",
			Value: gnode.Str(stringData(tok, "value", ""), tok.Pos),
		}
		if cond := stringData(tok, "condition", ""); cond != "" {
			attr.Condition = p.expr(cond, valueAt(tok, "condition"))
		}
		return attr
	default:
		// Attribute groups are handled by parseAttributeGroup in parseTag.
		p.expect(gadxtoken.Attribute)
		return nil
	}
}

func (p *Parser) parseIf() *gadxnode.IfStmt {
	tok := p.Token
	p.expect(gadxtoken.If)

	condStr := stringData(tok, "value", "")

	s := &gadxnode.IfStmt{
		NodePos: tok.Pos,
		Cond:    p.expr(condStr, valueAt(tok, "value")),
	}

	if p.Token.Token == gadxtoken.Indent {
		s.Body = p.parseBlock(s)
	}

	// Handle optional else-ifs and else
	for p.Token.Token == gadxtoken.ElseIf {
		elseIfTok := p.Token
		p.expect(gadxtoken.ElseIf)
		clause := &gadxnode.ElseIfClause{
			Cond: p.expr(stringData(elseIfTok, "value", ""), valueAt(elseIfTok, "value")),
		}
		if p.Token.Token == gadxtoken.Indent {
			clause.Body = p.parseBlock(s)
		}
		s.ElseIfs = append(s.ElseIfs, clause)
	}

	if p.Token.Token == gadxtoken.Else {
		p.expect(gadxtoken.Else)
		if p.Token.Token == gadxtoken.Indent {
			s.Else = p.parseBlock(s)
		}
	}

	s.NodeEnd = bodyEndIf(s)
	return s
}

func (p *Parser) parseFor() *gadxnode.ForStmt {
	tok := p.Token
	p.expect(gadxtoken.For)

	condStr := stringData(tok, "value", "")

	s := &gadxnode.ForStmt{
		NodePos: tok.Pos,
		Cond:    forHeader(p.expr(condStr, valueAt(tok, "value"))),
	}

	if p.Token.Token == gadxtoken.Indent {
		s.Body = p.parseBlock(s)
	}

	if p.Token.Token == gadxtoken.Else {
		p.expect(gadxtoken.Else)
		if p.Token.Token == gadxtoken.Indent {
			s.Else = p.parseBlock(s)
		}
	}

	s.NodeEnd = bodyEndFor(s)
	return s
}

// forHeader is the header of a `@for` with its iterable whole: read as a plain
// expression, `x in list ?? []` is `(x in list) ?? []` — `in` binds tighter
// than `??` and the ternary —, a condition, not a loop over `list ?? []`
// (x undeclared). An `ident in A` that a `??` or a `? :` holds on its left is
// made `ident in (A ?? B)`, `ident in (A ? B : C)`; in the key-value form
// (`k, v in …`) its second element. `&&`, `||` are left as they are: a
// condition of a loop may be written so.
func forHeader(e gnode.Expr) gnode.Expr {
	switch t := e.(type) {
	case *gnode.ArrayExpr:
		if len(t.Elements) == 2 {
			t.Elements[1] = liftIn(t.Elements[1])
		}
		return t
	case *gnode.MultiParenExpr:
		if len(t.PositionalElements) == 2 {
			t.PositionalElements[1] = liftIn(t.PositionalElements[1])
		}
		return t
	}
	return liftIn(e)
}

// liftIn is e with the `ident in A` on its left lifted over the `??` or the
// ternary that holds it: `(v in A) ?? B` is `v in (A ?? B)`; e itself when
// there is none.
func liftIn(e gnode.Expr) gnode.Expr {
	switch t := e.(type) {
	case *gnode.BinaryExpr:
		if t.Token != token.Nullich {
			return e
		}
		in, ok := liftIn(t.LHS).(*gnode.BinaryExpr)
		if !ok || in.Token != token.In {
			return e
		}
		if _, isIdent := in.LHS.(*gnode.IdentExpr); !isIdent {
			return e
		}
		t.LHS = in.RHS
		in.RHS = t
		return in
	case *gnode.CondExpr:
		in, ok := liftIn(t.Cond).(*gnode.BinaryExpr)
		if !ok || in.Token != token.In {
			return e
		}
		if _, isIdent := in.LHS.(*gnode.IdentExpr); !isIdent {
			return e
		}
		t.Cond = in.RHS
		in.RHS = t
		return in
	}
	return e
}

func (p *Parser) parseAssignment() *gadxnode.AssignStmt {
	tok := p.Token
	p.expect(gadxtoken.Assignment)

	x := stringData(tok, "x", "")
	op := stringData(tok, "op", "")
	valueStr := stringData(tok, "value", "")

	s := &gadxnode.AssignStmt{
		NodePos: tok.Pos,
		NodeEnd: tok.Pos + source.Pos(len(tok.Literal)),
		Op:      op,
		RHS:     p.expr(valueStr, valueAt(tok, "value")),
	}

	if x != "" {
		s.LHS = gnode.EIdent(x, tok.Pos)
	}

	return s
}

func (p *Parser) parseCode() *gadxnode.CodeStmt {
	tok := p.Token
	p.expect(gadxtoken.Code)

	s := &gadxnode.CodeStmt{
		NodePos: tok.Pos,
		NodeEnd: tok.Pos + source.Pos(len(tok.Literal)),
	}

	if values, ok := tok.GetOk("values"); ok {
		switch v := values.(type) {
		case []string:
			positions, _ := tokenValuePos(tok)
			// Multi-line code (~~) — join lines and parse as full GAD source.
			// Lines are verbatim (indentation preserved) and joined with the
			// original newlines, so parsing at the first line's base position
			// keeps every statement mapped to its real source line/column.
			if tok.Literal == "" {
				joined := strings.Join(v, "\n")
				s.Block, s.Source = true, joined
				if trimmed := strings.TrimSpace(joined); trimmed != "" {
					base := noBase
					if len(positions) > 0 {
						base = positions[0]
					}
					stmts, err := parseGadAt(joined, base, false)
					if err != nil {
						p.Error(tok.Pos, err.Error())
						return s
					}
					s.Stmts = stmts
				}
				if len(s.Stmts) > 0 {
					s.NodeEnd = s.Stmts[len(s.Stmts)-1].End()
				}
				return s
			}
			// Single-line code (~) — parse each value as an individual statement
			// at the base position of its content, offset by any leading
			// whitespace TrimSpace removes.
			for i, line := range v {
				trimmed := strings.TrimSpace(line)
				if trimmed == "" {
					continue
				}
				base := noBase
				if i < len(positions) {
					lead := source.Pos(len(line) - len(strings.TrimLeft(line, " \t")))
					base = positions[i] + lead
				}
				stmt, err := parseGadFirstStmtAt(trimmed, base, false)
				if err != nil {
					p.errorAt(tok.Pos, err)
					continue
				}
				s.Stmts = append(s.Stmts, stmt)
			}
		}
	}

	return s
}

// valueAt is where the token's data key (its "value", "condition"…) begins in
// the source: the scanner's valuePos for the value when it recorded one, else
// where the text is in the token's literal — the directive keyword, `@for`,
// comes before it —, else the token's own position.
func valueAt(tok gadparser.PToken, key string) source.Pos {
	if key == "value" {
		if positions, ok := tokenValuePos(tok); ok && len(positions) > 0 {
			return positions[0]
		}
	}
	if tok.Pos == source.NoPos {
		return tok.Pos
	}
	if v := stringData(tok, key, ""); v != "" {
		if i := strings.LastIndex(tok.Literal, v); i >= 0 {
			return tok.Pos + source.Pos(i)
		}
	}
	return tok.Pos
}

// tokenValuePos returns the per-value base positions recorded by the scanner
// for a code token, if present.
func tokenValuePos(tok gadparser.PToken) (positions []source.Pos, ok bool) {
	if v, has := tok.GetOk("valuePos"); has {
		positions, ok = v.([]source.Pos)
	}
	return
}

// parseInclude lowers the `@include` directive to the Gad `include` statement,
// compiling the named source file(s) inline (see the Gad `include` statement).
//
//	@include "path.gad"                 // include "path.gad"
//	@include ("a.gad", "b.gad", …)      // include ("a.gad", "b.gad", …)
func (p *Parser) parseInclude() *gadxnode.CodeStmt {
	tok := p.Token
	p.expect(gadxtoken.Include)

	args := stringData(tok, "args", "")
	argOff, _ := strconv.Atoi(stringData(tok, "argoff", "0"))

	// Gad's `include` requires parentheses. The `@include (…)` form already has
	// them; the `@include "x"` (single string) form does not, so wrap it. Either
	// way the arguments are a verbatim slice of the .gadx source, so the fragment
	// base is set to map every path back to its original offset (see parseGadAt):
	// base + (arg's offset in gadSrc) == arg's absolute position in the file.
	var prefix, suffix string
	if strings.HasPrefix(args, "(") {
		prefix = "include "
	} else {
		prefix, suffix = "include (", ")"
	}
	gadSrc := prefix + args + suffix
	base := tok.Pos + source.Pos(argOff) - source.Pos(len(prefix))

	stmts, err := parseGadAt(gadSrc, base, false)
	s := &gadxnode.CodeStmt{
		NodePos:   tok.Pos,
		NodeEnd:   tok.Pos + source.Pos(len(tok.Literal)),
		Directive: "include",
		Args:      args,
	}
	if err != nil {
		p.errorAt(tok.Pos, err)
		return s
	}
	if stmts != nil {
		// Anchor the statement keyword at the directive's `@include` (the synthetic
		// prefix would otherwise shift it by the wrap padding).
		if inc, ok := stmts[0].(*gnode.IncludeStmt); ok {
			inc.IncludePos = tok.Pos
		}
		s.Stmts = stmts
	}
	return s
}

// parseImportModule lowers the `@import` directive to Gad's import statement,
// parsed as written — a verbatim slice of the .gadx source at its own offset,
// so every node (the module name, each name bound) keeps its position in the
// file:
//
//	@import "m"                        // import("m")
//	@import "m" as name                // name := import("m")
//	@import { a, b: c, d = 1 } from "m" // { a, b: c, d = 1 } := import("m")
//	@import name from "m"              // { main: name } := import("m")
func (p *Parser) parseImportModule() *gadxnode.CodeStmt {
	tok := p.Token
	p.expect(gadxtoken.ImportModule)

	s := &gadxnode.CodeStmt{
		NodePos:   tok.Pos,
		NodeEnd:   tok.Pos + source.Pos(len(tok.Literal)),
		Directive: "import",
	}
	stmts, err := parseGadAt(tok.Literal, tok.Pos, false)
	if err != nil {
		p.errorAt(tok.Pos, err)
		return s
	}
	s.Stmts = stmts
	return s
}

// =============================================================================
// Function and component parameter parsing
// =============================================================================

// sigFuncPrefix is prepended to a directive signature to reconstruct a Gad func
// expression for parsing.
const sigFuncPrefix = "func "

// parseGadxSignature turns a directive signature — `name`, `name(params)`,
// `name[T constraint, …](params) <return>` — into a Gad FuncType by
// reconstructing a func expression and parsing it with the Gad parser, so
// parameter types, type parameters and return types are all supported. sigPos is
// the source position of the signature's first character; the `func ` prefix is
// compensated so the signature's tokens keep their original positions. A text
// that is no signature gives its errors, each at its position in the source.
func parseGadxSignature(sig string, sigPos source.Pos) (*gnode.FuncType, []htmlSubError) {
	// Map the signature's tokens back onto the original source: only the short
	// `func ` prefix is compensated (parsing directly as a statement, rather than
	// via parseExprStr, avoids the extra `return ` overhead — so positions still
	// resolve even for directives that begin near the start of the file).
	base := noBase
	if sigPos != source.NoPos {
		if b := sigPos - source.Pos(len(sigFuncPrefix)); b >= 1 {
			base = b
		}
	}
	stmt, err := parseGadFirstStmtAt(sigFuncPrefix+sig+" => nil", base, false)
	if err != nil {
		return nil, subErrors(sigPos, err, func(off int) source.Pos {
			if sigPos == source.NoPos {
				return sigPos
			}
			return sigPos + source.Pos(min(max(0, off-len(sigFuncPrefix)), len(sig)))
		})
	}
	switch v := stmt.(type) {
	case *gnode.FuncStmt:
		if v.Func != nil {
			return v.Func.Type, nil
		}
	case *gnode.ExprStmt:
		if fe, ok := v.Expr.(*gnode.FuncExpr); ok {
			return fe.Type, nil
		}
	}
	return nil, []htmlSubError{{sigPos, "expected a signature: name(params) <return>"}}
}

// sigParts parses a directive signature at sigPos and returns its components. A
// signature that does not parse is an error at its place, never dropped (its
// params would be unresolved names in the body): empty parts, only to go on.
func (p *Parser) sigParts(sig string, sigPos source.Pos, fallbackName string) (name string, typeParams []*gnode.TypedIdentExpr, params *gnode.FuncParams, ret []*gnode.TypedIdentExpr) {
	// A comp/func name may be no Gad identifier (dashes, a word of the
	// language): one of the same length is read in its place, so positions are
	// unchanged; the real name comes from fallbackName. A name alone takes no
	// parameters.
	parseSig := sig
	if end := strings.IndexAny(sig, "[( <"); end != 0 {
		if end < 0 {
			end = len(sig)
		}
		parseSig = strings.Repeat("x", end) + sig[end:]
		if end == len(sig) {
			parseSig += "()"
		}
	}
	// gadx separates named parameters with `,`; Gad uses `;`. Rewrite it (a
	// length-preserving one-byte change, so positions are kept).
	parseSig = translateSigParams(parseSig)

	ft, errs := parseGadxSignature(parseSig, sigPos)
	for _, e := range errs {
		p.Error(e.pos, e.msg)
	}
	if ft == nil {
		return fallbackName, nil, &gnode.FuncParams{}, nil
	}
	return fallbackName, ft.TypeParams, &ft.Params, ft.Return
}

// translateSigParams rewrites the gadx parameter list inside a signature's outer
// `(…)` into Gad syntax (see gadxToGadParams), preserving positions.
func translateSigParams(sig string) string {
	op := strings.IndexByte(sig, '(')
	if op < 0 {
		return sig
	}
	cp := matchParen(sig, op)
	if cp <= op {
		return sig
	}
	return sig[:op+1] + gadxToGadParams(sig[op+1:cp]) + sig[cp:]
}

// sigParamsRaw returns the parameter list written inside the signature's outer
// `(…)`, or "" when the signature has no parameter list.
func sigParamsRaw(sig string) string {
	op := strings.IndexByte(sig, '(')
	if op < 0 {
		return ""
	}
	cp := matchParen(sig, op)
	if cp <= op {
		return ""
	}
	return strings.TrimSpace(sig[op+1 : cp])
}

// matchParen returns the index of the `)` matching the `(` at open, or -1.
func matchParen(s string, open int) int {
	depth := 0
	var quote byte
	escaped := false
	for i := open; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == quote:
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'', '`':
			quote = c
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return -1
}

// gadxToGadParams turns the comma before the first named parameter (`name=…` or
// `**rest`) into a `;`, converting a gadx parameter list (positional and named
// both comma-separated) into Gad syntax. The single-byte change preserves every
// parameter's source position.
// hasTopLevelSemicolon reports whether s contains a `;` outside any quotes or
// brackets (the positional/named separator).
func hasTopLevelSemicolon(s string) bool {
	depth := 0
	var quote byte
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == quote:
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			quote = c
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		case ';':
			if depth == 0 {
				return true
			}
		}
	}
	return false
}

func gadxToGadParams(params string) string {
	// If the params already carry a top-level `;`, they are already in Gad's
	// `positional; named` shape — the named params after it are comma-separated in
	// both dialects — so nothing needs translating. Inserting another `;` here
	// would corrupt a `; a=1, b=2` list into the invalid `; a=1; b=2`.
	if hasTopLevelSemicolon(params) {
		return params
	}
	parts := splitTopLevelArgs(params)
	namedIdx := -1
	for i, p := range parts {
		tp := strings.TrimSpace(p)
		if strings.HasPrefix(tp, "**") || topLevelAssignIndex(tp) >= 0 {
			namedIdx = i
			break
		}
	}
	if namedIdx <= 0 {
		return params
	}
	b := []byte(params)
	depth, count := 0, 0
	var quote byte
	escaped := false
	for i := 0; i < len(b); i++ {
		c := b[i]
		if quote != 0 {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == quote:
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'', '`':
			quote = c
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
		case ',':
			if depth == 0 {
				if count++; count == namedIdx {
					b[i] = ';'
					return string(b)
				}
			}
		}
	}
	return params
}

// parseFuncParams parses function parameters from an args string.
func (p *Parser) parseFuncParams(argsStr string, pos source.Pos) *gnode.FuncParams {
	params, err := parseFuncParamsString(argsStr)
	if err != nil {
		panic(fmt.Errorf("parsing func params failed: %v", err))
	}
	return params
}

// =============================================================================
// Surviving content below — preserved exactly as-is
// =============================================================================

// parseAttributeGroup splits the raw inner text of an attribute group into one
// or more attributes. Entries are separated by top-level commas or newlines,
// mirroring GAD KeyValueArray `(; … )`. A trailing `? condition` on the group
// applies to every attribute in it.
func (p *Parser) parseAttributeGroup(tok gadparser.PToken) []*gadxnode.TagAttribute {
	inner := stringData(tok, "inner", "")

	var cond gnode.Expr
	if condStr := stringData(tok, "condition", ""); condStr != "" {
		cond = p.expr(condStr, valueAt(tok, "condition"))
	}

	base := tok.Pos + 1 // byte after the opening '['
	if v, ok := tok.GetOk("innerPos"); ok {
		if pos, ok := v.(source.Pos); ok {
			base = pos
		}
	}

	var attrs []*gadxnode.TagAttribute
	for _, span := range splitAttributeEntries(inner) {
		attr := p.parseAttributeEntry(inner[span.start:span.end], base+source.Pos(span.start))
		if attr == nil {
			continue
		}
		if cond != nil {
			attr.Condition = cond
		}
		attrs = append(attrs, attr)
	}
	return attrs
}

// isAttrNameChar reports whether c is valid in an attribute name. Names allow
// HTML/framework punctuation such as `xlink:href`, `data-x`, `@click`, `v.on`.
// singleQuotedString reports whether v is exactly one double-quoted string
// literal — its opening `"` is matched by a closing `"` at the very end (honoring
// `\` escapes) — and returns the unquoted content. An expression that only
// happens to start and end with a quote (`"a" + x + "b"`) is not one: its first
// string closes before the end, so it is parsed as an expression instead.
func singleQuotedString(v string) (content string, ok bool) {
	if len(v) < 2 || v[0] != '"' {
		return "", false
	}
	for i := 1; i < len(v); i++ {
		switch v[i] {
		case '\\':
			i++ // skip the escaped character
		case '"':
			return v[1:i], i == len(v)-1
		}
	}
	return "", false
}

func isAttrNameChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9') || c == '_' || c == '-' || c == ':' || c == '@' || c == '.'
}

// readQuotedAttrName reads a `"…"` attribute name at i, returning the name with
// its escapes read and the index just past the closing quote.
func readQuotedAttrName(entry string, i int) (name string, end int, ok bool) {
	for j := i + 1; j < len(entry); j++ {
		switch entry[j] {
		case '\\':
			j++
		case '"':
			if v, err := strconv.Unquote(entry[i : j+1]); err == nil {
				return v, j + 1, true
			}
			return "", 0, false
		}
	}
	return "", 0, false
}

// parseAttributeEntry parses a single `name`, `name=value` or `name="raw"`
// attribute from an entry slice. base is the absolute position of entry[0], so
// the value expression maps back to the original source.
func (p *Parser) parseAttributeEntry(entry string, base source.Pos) *gadxnode.TagAttribute {
	// Skip leading whitespace, advancing base to keep positions aligned.
	i := 0
	for i < len(entry) && (entry[i] == ' ' || entry[i] == '\t' || entry[i] == '\n' || entry[i] == '\r') {
		i++
	}

	// A `**expr` spread attribute: its expression is a dict / keyValueArray of
	// name→value. Emitted by the formatter for interpolated-name attributes
	// (`data-{key}=v`), so it must round-trip.
	if strings.HasPrefix(entry[i:], "**") {
		exprStr := strings.TrimSpace(entry[i+2:])
		if exprStr == "" {
			return nil
		}
		return &gadxnode.TagAttribute{Spread: p.expr(exprStr, base+source.Pos(i+2))}
	}

	var name string
	if i < len(entry) && entry[i] == '"' {
		// A quoted name says what the bare form cannot: `"@submit.prevent"` or
		// any name holding punctuation the name rules stop at. Unquoted it
		// would end at the first such character, and the entry used to be
		// dropped whole — the attribute simply did not reach the page, with
		// nothing said about it.
		q, end, ok := readQuotedAttrName(entry, i)
		if !ok {
			return nil
		}
		name, i = q, end
	} else {
		nameStart := i
		for i < len(entry) && isAttrNameChar(entry[i]) {
			i++
		}
		if i == nameStart {
			return nil
		}
		name = entry[nameStart:i]
	}

	j := i
	for j < len(entry) && (entry[j] == ' ' || entry[j] == '\t' || entry[j] == '\n' || entry[j] == '\r') {
		j++
	}
	if j >= len(entry) || entry[j] != '=' {
		// Boolean/flag attribute.
		return &gadxnode.TagAttribute{Name: name, IsRaw: true, IsFlag: true}
	}

	// name = value
	valOffset := j + 1
	for valOffset < len(entry) && (entry[valOffset] == ' ' || entry[valOffset] == '\t' || entry[valOffset] == '\n' || entry[valOffset] == '\r') {
		valOffset++
	}
	value := strings.TrimSpace(entry[valOffset:])

	attr := &gadxnode.TagAttribute{Name: name}
	if value == "@empty" {
		// Present and empty. A plain "" is falsy and the renderer drops falsy
		// values, which is what makes `[hidden=cond]` disappear; gadx.EMPTY is
		// how an attribute says it is there with nothing in it.
		attr.Value = emptyAttrValue(base + source.Pos(valOffset))
	} else if lit, ok := singleQuotedString(value); ok {
		// A single quoted string is a raw literal value (`class="card"`); an
		// expression that merely starts and ends with a quote (`"a-" + x + "-b"`)
		// is NOT — it is parsed as an expression below.
		attr.IsRaw = true
		attr.Value = gnode.Str(lit, base+source.Pos(valOffset))
	} else if value != "" {
		attr.Value = p.expr(value, base+source.Pos(valOffset))
	}
	return attr
}

// attrSpan marks a [start,end) slice of the group's inner text.
type attrSpan struct{ start, end int }

// splitAttributeEntries splits inner attribute text on top-level commas and
// newlines, ignoring separators inside strings, parentheses, brackets and
// braces. Empty spans are dropped.
func splitAttributeEntries(inner string) []attrSpan {
	var spans []attrSpan
	var (
		paren, bracket, brace int
		quote                 byte
		escaped               bool
		start                 = 0
	)
	flush := func(end int) {
		if strings.TrimSpace(inner[start:end]) != "" {
			spans = append(spans, attrSpan{start, end})
		}
		start = end + 1
	}
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if quote != 0 {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			quote = c
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '[':
			bracket++
		case ']':
			if bracket > 0 {
				bracket--
			}
		case '{':
			brace++
		case '}':
			if brace > 0 {
				brace--
			}
		case ',', '\n':
			if paren == 0 && bracket == 0 && brace == 0 {
				flush(i)
			}
		}
	}
	if strings.TrimSpace(inner[start:]) != "" {
		spans = append(spans, attrSpan{start, len(inner)})
	}
	return spans
}

// parseGlobal parses `@global` in any form:
//
//	@global a                      // single
//	@global a, b, c = 1            // comma-separated, with a default
//	@global a, b, d !?= 2          // absent-only default
//	@global x y z                  // legacy space-separated names
//	@global (a                     // parenthesized, may span lines
//	    b, c = 2)
//
// The declaration body is wrapped in a Gad grouped `global (…)` declaration so
// every form (including `=` / `!?=` defaults) is handled by Gad natively. The
// legacy space-separated form is normalized to commas first.
func (p *Parser) parseGlobal() *gadxnode.GlobalStmt {
	tok := p.Token
	p.expect(gadxtoken.Global)

	s := &gadxnode.GlobalStmt{
		NodePos: tok.Pos,
		NodeEnd: tok.Pos + source.Pos(len(tok.Literal)),
	}

	inner := strings.TrimSpace(stringData(tok, "value", ""))
	if inner == "" {
		return s
	}

	// Legacy space-separated names (no comma, `=` or newline) → comma-separated:
	// `@global a b c` declares three globals. This applies only to the bare form;
	// the parenthesized form (`@global (x int)`) is passed verbatim so it can
	// carry typed names — `x int` there is one typed global, not two.
	content := inner
	verbatim := true
	isParen, _ := tok.Get("paren").(bool)
	if !isParen && !strings.ContainsAny(inner, ",=\n") {
		content = strings.Join(strings.Fields(inner), ", ")
		verbatim = content == inner
	}

	base := noBase
	if verbatim {
		if v, ok := tok.GetOk("innerPos"); ok {
			if pos, ok := v.(source.Pos); ok {
				if b := pos - source.Pos(len("global (")); b >= 1 {
					base = b
				}
			}
		}
	}

	stmt, err := parseGadFirstStmtAt("global ("+content+")", base, false)
	if err != nil {
		p.Error(tok.Pos, err.Error())
		return s
	}
	if declStmt, ok := stmt.(*gnode.DeclStmt); ok {
		if decl, ok := declStmt.Decl.(*gnode.GenDecl); ok && decl.Tok == token.Global {
			s.Decl = decl
		}
	}
	return s
}

// parseParam parses `@param`, the gadx analog of Gad's top-level `param`
// declaration (the parameters the compiled template receives). It accepts the
// same forms as `@global`:
//
//	@param a                       // single
//	@param a, b, c = 1             // comma-separated, with a default
//	@param (a, b, *rest)           // positional + variadic
//	@param (a; b = 1, **named)     // named section (after `;`) + named-variadic
//	@param (a                      // parenthesized, may span lines
//	    b, *rest)
//
// The body is wrapped in a Gad grouped `param (…)` declaration so every form is
// handled by Gad natively; the resulting GenDecl (Tok == token.Param) is stored.
func (p *Parser) parseParam() *gadxnode.ParamStmt {
	tok := p.Token
	p.expect(gadxtoken.Param)

	s := &gadxnode.ParamStmt{
		NodePos: tok.Pos,
		NodeEnd: tok.Pos + source.Pos(len(tok.Literal)),
	}

	inner := strings.TrimSpace(stringData(tok, "value", ""))
	if inner == "" {
		return s
	}

	base := noBase
	if v, ok := tok.GetOk("innerPos"); ok {
		if pos, ok := v.(source.Pos); ok {
			if b := pos - source.Pos(len("param (")); b >= 1 {
				base = b
			}
		}
	}

	stmt, err := parseGadFirstStmtAt("param ("+inner+")", base, false)
	if err != nil {
		p.Error(tok.Pos, err.Error())
		return s
	}
	if declStmt, ok := stmt.(*gnode.DeclStmt); ok {
		if decl, ok := declStmt.Decl.(*gnode.GenDecl); ok && decl.Tok == token.Param {
			// A single positional param needs no parentheses (`param a`); drop the
			// wrapping parens so it round-trips as `@param a`. A lone named spec
			// (`param (; x)`) keeps them.
			if len(decl.Specs) == 1 {
				if _, ok := decl.Specs[0].(*gnode.ParamSpec); ok {
					decl.Lparen = source.NoPos
					decl.Rparen = source.NoPos
				}
			}
			s.Decl = decl
		}
	}
	return s
}

func (p *Parser) parseVar() *gadxnode.VarStmt {
	tok := p.Token
	p.expect(gadxtoken.Var)

	decl, decls := p.parseGadDeclDirective(tok, token.Var)

	s := &gadxnode.VarStmt{
		NodePos: tok.Pos,
		NodeEnd: tok.Pos + source.Pos(len(tok.Literal)),
		Decl:    decl,
		Decls:   decls,
	}
	return s
}

func (p *Parser) parseConst() *gadxnode.ConstStmt {
	tok := p.Token
	p.expect(gadxtoken.Const)

	decl, decls := p.parseGadDeclDirective(tok, token.Const)

	s := &gadxnode.ConstStmt{
		NodePos: tok.Pos,
		NodeEnd: tok.Pos + source.Pos(len(tok.Literal)),
		Decl:    decl,
		Decls:   decls,
	}
	return s
}

// parseEnum parses `@enum IDENT ( … )`. The parenthesized body holds the enum
// fields (same syntax as a `@var` declaration, plus the Gad enum extras `bit`
// and `+`/`-`). It is rewritten into a Gad `enum IDENT { … }` statement and
// parsed by Gad, so every field form is handled natively. The body is parsed at
// its original source position so field positions are preserved.
func (p *Parser) parseEnum() *gadxnode.EnumStmt {
	tok := p.Token
	p.expect(gadxtoken.Enum)

	name := stringData(tok, "name", "")
	s := &gadxnode.EnumStmt{
		NodePos:  tok.Pos,
		NodeEnd:  tok.Pos + source.Pos(len(tok.Literal)),
		Name:     name,
		Exported: stringData(tok, "exported", "") == "true",
	}

	inner := stringData(tok, "value", "")
	prefix := "enum " + name + " { "

	base := noBase
	if v, ok := tok.GetOk("innerPos"); ok {
		if pos, ok := v.(source.Pos); ok {
			if b := pos - source.Pos(len(prefix)); b >= 1 {
				base = b
			}
		}
	}

	// the brace on a line of its own: the last field may have a `//` comment
	stmt, err := parseGadFirstStmtAt(prefix+inner+"\n}", base, false)
	if err != nil {
		p.Error(tok.Pos, err.Error())
		return s
	}
	if enumStmt, ok := stmt.(*gnode.EnumStmt); ok {
		s.Decl = enumStmt
	} else {
		p.Error(tok.Pos, "expected enum declaration")
	}
	return s
}

// parseClass reads an `@class` / `@export class` directive: its body is a Gad
// class body, parsed as the `class NAME { … }` statement at its original
// position.
func (p *Parser) parseClass() *gadxnode.ClassStmt {
	tok := p.Token
	p.expect(gadxtoken.Class)

	name := stringData(tok, "name", "")
	s := &gadxnode.ClassStmt{
		NodePos:  tok.Pos,
		NodeEnd:  tok.Pos + source.Pos(len(tok.Literal)),
		Name:     name,
		Exported: stringData(tok, "exported", "") == "true",
	}

	if msg := stringData(tok, "error", ""); msg != "" {
		p.Error(tok.Pos, msg)
		return s
	}

	inner := stringData(tok, "value", "")
	prefix := "class " + name + " { "

	base := noBase
	if v, ok := tok.GetOk("innerPos"); ok {
		if pos, ok := v.(source.Pos); ok {
			if b := pos - source.Pos(len(prefix)); b >= 1 {
				base = b
			}
		}
	}

	stmt, err := parseGadFirstStmtAt(prefix+inner+" }", base, false)
	if err != nil {
		p.Error(tok.Pos, err.Error())
		return s
	}
	if decl, ok := stmt.(*gnode.TypeDeclStmt); ok {
		s.Decl = decl
	} else {
		p.Error(tok.Pos, "expected class declaration")
	}
	return s
}

// parseGadDeclDirective parses the body of a `@var`/`@const` directive. The body
// (bare or parenthesized) is wrapped in a Gad grouped declaration `kw ( … )` so
// both single and comma/newline-separated forms parse uniformly and `const`
// initializer requirements are enforced by Gad. The body is parsed at its
// original source position so declaration positions are preserved.
func (p *Parser) parseGadDeclDirective(tok gadparser.PToken, want token.Token) (*gnode.GenDecl, []gadxnode.VarDecl) {
	inner := stringData(tok, "value", "")
	keyword := "var"
	if want == token.Const {
		keyword = "const"
	}
	prefix := keyword + " ("

	base := noBase
	if v, ok := tok.GetOk("innerPos"); ok {
		if pos, ok := v.(source.Pos); ok {
			if b := pos - source.Pos(len(prefix)); b >= 1 {
				base = b
			}
		}
	}

	stmt, err := parseGadFirstStmtAt(prefix+inner+")", base, false)
	if err != nil {
		p.Error(tok.Pos, err.Error())
		return nil, nil
	}
	declStmt, ok := stmt.(*gnode.DeclStmt)
	if !ok {
		p.Error(tok.Pos, fmt.Sprintf("expected %s declaration", want.String()))
		return nil, nil
	}
	decl, ok := declStmt.Decl.(*gnode.GenDecl)
	if !ok || decl.Tok != want {
		p.Error(tok.Pos, fmt.Sprintf("expected %s declaration", want.String()))
		return nil, nil
	}
	normalizeValueSpecValues(decl)
	return decl, varDeclsFromGenDecl(decl)
}

func normalizeValueSpecValues(decl *gnode.GenDecl) {
	for _, spec := range decl.Specs {
		valueSpec, ok := spec.(*gnode.ValueSpec)
		if !ok || len(valueSpec.Values) >= len(valueSpec.Idents) {
			continue
		}
		values := make([]gnode.Expr, len(valueSpec.Idents))
		copy(values, valueSpec.Values)
		valueSpec.Values = values
	}
}

func varDeclsFromGenDecl(decl *gnode.GenDecl) []gadxnode.VarDecl {
	var decls []gadxnode.VarDecl
	for _, spec := range decl.Specs {
		valueSpec, ok := spec.(*gnode.ValueSpec)
		if !ok {
			continue
		}
		for i, ident := range valueSpec.Idents {
			var init gnode.Expr
			if i < len(valueSpec.Values) {
				init = valueSpec.Values[i]
			}
			decls = append(decls, gadxnode.VarDecl{Name: ident.Name, Init: init})
		}
	}
	return decls
}

func (p *Parser) parseFunc() *gadxnode.FuncDecl {
	tok := p.Token
	p.expect(gadxtoken.Func)

	sig := stringData(tok, "sig", "")
	sigOff, _ := strconv.Atoi(stringData(tok, "sigoff", "0"))
	exported := stringData(tok, "exported", "") == "true"
	name, typeParams, params, ret := p.sigParts(sig, tok.Pos+source.Pos(sigOff), stringData(tok, "value", tok.Literal))

	f := &gadxnode.FuncDecl{
		NodePos:    tok.Pos,
		Name:       name,
		TypeParams: typeParams,
		Params:     params,
		Return:     ret,
		ParamsRaw:  sigParamsRaw(sig),
		Exported:   exported,
	}

	if p.Token.Token == gadxtoken.Indent {
		f.Body = p.parseBlock(f)
	}

	if len(f.Body) > 0 {
		f.NodeEnd = f.Body[len(f.Body)-1].End()
	} else {
		f.NodeEnd = tok.Pos + source.Pos(len(tok.Literal))
	}
	return f
}

func (p *Parser) parseComp() *gadxnode.CompDecl {
	tok := p.Token
	p.expect(gadxtoken.Comp)

	sig := stringData(tok, "sig", "")
	sigOff, _ := strconv.Atoi(stringData(tok, "sigoff", "0"))
	exported := stringData(tok, "exported", "") == "true"
	main := stringData(tok, "main", "") == "true"
	name, typeParams, params, ret := p.sigParts(sig, tok.Pos+source.Pos(sigOff), stringData(tok, "value", tok.Literal))

	comp := &gadxnode.CompDecl{
		NodePos:    tok.Pos,
		Name:       name,
		ID:         strings.ReplaceAll(name, "-", "__"),
		TypeParams: typeParams,
		Params:     params,
		Return:     ret,
		ParamsRaw:  sigParamsRaw(sig),
		Exported:   exported,
		Main:       main,
	}

	p.compStack = append(p.compStack, comp)
	if p.Token.Token == gadxtoken.Indent {
		comp.Body = p.parseBlock(comp)
	}
	p.compStack = p.compStack[:len(p.compStack)-1]

	if len(comp.Body) > 0 {
		comp.NodeEnd = comp.Body[len(comp.Body)-1].End()
	} else {
		comp.NodeEnd = tok.Pos + source.Pos(len(tok.Literal))
	}
	p.comps = append(p.comps, comp)
	return comp
}

// posData reads a source.Pos stored on a scanner token (e.g. "namePos"),
// returning noBase when absent.
func posData(tok gadparser.PToken, key string) source.Pos {
	if v, ok := tok.GetOk(key); ok {
		if p, ok := v.(source.Pos); ok {
			return p
		}
	}
	return noBase
}

// parseSlotNameExpr parses an interpolated slot name (the content of `@slot "…"`
// / `@slot #"…"`) as a Gad template string `#"…"`, so `{expr}` interpolations
// are evaluated at render time. namePos is the absolute position of the content;
// it is offset by the synthetic `#"` prefix so the parsed expression preserves
// the original source positions.
func parseSlotNameExpr(content string, namePos source.Pos) gnode.Expr {
	delim := `"`
	if strings.Contains(content, `"`) {
		delim = "`"
	}
	pos := namePos
	if pos != noBase {
		pos -= 2 // account for the synthetic `#"` (or "#`") prefix
	}
	return parseExprStr("#"+delim+content+delim, pos)
}

func (p *Parser) parseSlot() *gadxnode.SlotDecl {
	tok := p.Token
	p.expect(gadxtoken.Slot)

	name := stringData(tok, "value", tok.Literal)
	argsStr := stringData(tok, "args", "")
	scope := p.parseFuncParams(argsStr, tok.Pos)

	s := &gadxnode.SlotDecl{
		NodePos:  tok.Pos,
		Name:     name,
		ID:       strings.ReplaceAll(name, "-", "__"),
		Scope:    scope,
		ScopeRaw: strings.TrimSpace(argsStr),
	}

	if _, ok := tok.GetOk("nameExpr"); ok {
		s.NameExpr = parseSlotNameExpr(name, posData(tok, "namePos"))
		// The interpolated name is not a valid identifier; use a synthetic id
		// (unique per source position) for the generated local variables.
		s.ID = fmt.Sprintf("d%d", tok.Pos)
	}

	if comp := p.currentComp(); comp != nil {
		comp.Slots = append(comp.Slots, s)
	}

	if p.Token.Token == gadxtoken.Indent {
		s.Body = p.parseBlock(s)
		if len(s.Body) > 0 {
			if w, ok := s.Body[0].(*gadxnode.WrapStmt); ok {
				s.Wrap = w
				s.Body = s.Body[1:]
			}
		}
	}

	if len(s.Body) > 0 {
		s.NodeEnd = s.Body[len(s.Body)-1].End()
	} else {
		s.NodeEnd = tok.Pos + source.Pos(len(tok.Literal))
	}
	return s
}

func (p *Parser) parseSlotPass() *gadxnode.SlotPassStmt {
	tok := p.Token
	p.expect(gadxtoken.SlotPass)

	var (
		name     string
		argsStr  string
		nameExpr gnode.Expr
	)
	if _, ok := tok.GetOk("nameExpr"); ok {
		name = stringData(tok, "name", "")
		argsStr = stringData(tok, "args", "")
		nameExpr = parseSlotNameExpr(name, posData(tok, "namePos"))
	} else {
		header := strings.TrimSpace(stringData(tok, "header", stringData(tok, "value", "")))
		name = header
		if i := strings.Index(header, "("); i >= 0 && strings.HasSuffix(header, ")") {
			name = strings.TrimSpace(header[:i])
			argsStr = strings.TrimSpace(header[i+1 : len(header)-1])
		}
	}

	params, err := parseFuncParamsString(argsStr)
	if err != nil {
		panic(fmt.Errorf("parsing slot pass failed: %v", err))
	}

	s := &gadxnode.SlotPassStmt{
		NodePos:  tok.Pos,
		Name:     gnode.EIdent(name, tok.Pos),
		NameExpr: nameExpr,
		FuncType: &gnode.FuncType{
			FuncHeader: gnode.FuncHeader{Params: *params},
		},
	}

	if p.Token.Token == gadxtoken.Indent {
		s.Body = p.parseBlock(s)
	}

	if len(s.Body) > 0 {
		s.NodeEnd = s.Body[len(s.Body)-1].End()
	} else {
		s.NodeEnd = tok.Pos + source.Pos(len(tok.Literal))
	}
	return s
}

func (p *Parser) parseWrap() *gadxnode.WrapStmt {
	tok := p.Token
	p.expect(gadxtoken.Wrap)

	w := &gadxnode.WrapStmt{
		NodePos: tok.Pos,
	}
	w.Body = p.parseBlock(w)

	if len(w.Body) > 0 {
		w.NodeEnd = w.Body[len(w.Body)-1].End()
	}
	return w
}

func (p *Parser) parseCompCall() *gadxnode.CompCallStmt {
	tok := p.Token
	p.expect(gadxtoken.CompCall)

	name := stringData(tok, "value", tok.Literal)
	callee := stringData(tok, "callee", "")

	call := &gadxnode.CompCallStmt{
		NodePos: tok.Pos,
		Name:    name,
		Callee:  callee,
	}
	if callee != "" {
		call.Name = ""
		call.Func = p.expr(callee, valueAt(tok, "callee"))
	} else {
		call.Func = compCallFuncExpr(name, tok.Pos)
	}

	if header := stringData(tok, "args", ""); header != "" {
		// the arguments keep their positions: the header is in the literal
		base := noBase
		if i := strings.Index(tok.Literal, header); i >= 0 && tok.Pos != source.NoPos {
			base = tok.Pos + source.Pos(i)
		}
		args, err := parseCallArgsStringAt(header, base)
		if err != nil {
			panic(err)
		}
		call.Args = *args
	}

	if p.Token.Token == gadxtoken.Indent {
		block := p.parseBlock(call)
		var lastMainSlot *gadxnode.SlotPassStmt
		for _, child := range block {
			switch t := child.(type) {
			case *gadxnode.SlotPassStmt:
				call.SlotPass = append(call.SlotPass, t)
				lastMainSlot = nil
			case *gadxnode.CodeStmt:
				// Call-scope code: hoisted before the slot-pass declarations so
				// interpolated slot names and slot bodies can reference it.
				call.InitStmts = append(call.InitStmts, t)
			default:
				if t != nil {
					if lastMainSlot != nil {
						lastMainSlot.Body.Append(t)
						lastMainSlot.NodeEnd = t.End()
					} else {
						lastMainSlot = &gadxnode.SlotPassStmt{
							NodePos:  t.Pos(),
							NodeEnd:  t.End(),
							Name:     gnode.EIdent("main", 0),
							FuncType: gnode.ProxyFuncType(),
							Body:     gnode.Stmts{t},
							Implicit: true,
						}
						call.SlotPass = append(call.SlotPass, lastMainSlot)
					}
				}
			}
		}
	}

	call.NodeEnd = callEnd(call)
	return call
}

func (p *Parser) parseMatch() *gadxnode.MatchStmt {
	tok := p.Token
	p.expect(gadxtoken.Match)

	tagExpr := p.expr(stringData(tok, "value", ""), valueAt(tok, "value"))
	s := &gadxnode.MatchStmt{
		NodePos: tok.Pos,
		Tag:     tagExpr,
	}

	if p.Token.Token == gadxtoken.Indent {
		p.Next()
	next:
		switch p.Token.Token {
		case gadxtoken.Case:
			caseTok := p.Token
			p.expect(gadxtoken.Case)
			cc := &gadxnode.CaseClause{
				Expr: p.expr(stringData(caseTok, "value", ""), valueAt(caseTok, "value")),
			}
			if p.Token.Token == gadxtoken.Indent {
				cc.Body = p.parseBlock(s)
			}
			s.Cases = append(s.Cases, cc)
			goto next
		case gadxtoken.Else:
			p.expect(gadxtoken.Else)
			if p.Token.Token == gadxtoken.Indent {
				s.Default = p.parseBlock(s)
			}
		default:
			p.expect(gadxtoken.Case, gadxtoken.Else, gadxtoken.Outdent)
		}
		p.expect(gadxtoken.Outdent)
	}

	s.NodeEnd = matchEnd(s)
	return s
}

func (p *Parser) parseExport() *gadxnode.ExportStmt {
	tok := p.Token
	p.expect(gadxtoken.Export)

	name := stringData(tok, "name", stringData(tok, "value", ""))
	valueStr := stringData(tok, "value", "")

	e := &gadxnode.ExportStmt{
		NodePos: tok.Pos,
		NodeEnd: tok.Pos + source.Pos(len(tok.Literal)),
		Name:    name,
	}
	if valueStr != "" {
		// Parse the value as a full Gad expression (like `export name = expr` in
		// gad), preserving its source position. Anchor it at the value's offset
		// within the directive literal so error traces resolve correctly.
		base := tok.Pos
		if i := strings.LastIndex(tok.Literal, valueStr); i >= 0 {
			base = tok.Pos + source.Pos(i)
		}
		e.Value = p.expr(valueStr, base)
	}
	return e
}

// =============================================================================
// Helpers
// =============================================================================

func stringData(pt gadparser.PToken, key, def string) string {
	if v, ok := pt.GetOk(key); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return def
}

// exprReturnPrefix wraps expression fragments so gad parses them as an
// expression (handling {} dict literals etc.). Its length shifts the fragment
// base so parsed positions still map onto the original source.
const exprReturnPrefix = "return "

func parseExprStr(s string, pos source.Pos) gnode.Expr {
	expr, _ := parseExprStrErr(s, pos)
	return expr
}

// parseExprStrErr is parseExprStr with the errors of s — each at its
// position in the source —: an expression that is no gad (`1 +`) is an
// error, its text an identifier in its place only to go on.
func parseExprStrErr(s string, pos source.Pos) (gnode.Expr, []htmlSubError) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return gnode.EIdent("", pos), nil
	}
	// Map the fragment back onto the original source: pos marks where s begins,
	// lead skips whitespace TrimSpace removed, and the "return " prefix is
	// compensated so the expression itself lands at pos+lead.
	base := noBase
	lead := source.Pos(len(s) - len(strings.TrimLeft(s, " \t\r\n")))
	if pos != source.NoPos {
		if b := pos + lead - source.Pos(len(exprReturnPrefix)); b >= 1 {
			base = b
		}
	}
	stmt, err := parseGadFirstStmtAt(exprReturnPrefix+trimmed, base, false)
	if err != nil {
		// an error at its offset in the fragment, mapped onto the source:
		// past the "return " prefix, from where the expression begins
		at := func(off int) source.Pos {
			if pos == source.NoPos {
				return pos
			}
			return pos + lead + source.Pos(max(0, off-len(exprReturnPrefix)))
		}
		return gnode.EIdent(trimmed, pos), subErrors(pos, err, at)
	}
	if rs, ok := stmt.(*gnode.ReturnStmt); ok && rs.Result != nil {
		return rs.Result, nil
	}
	return gnode.EIdent(trimmed, pos), nil
}

// subErrors are the errors of a fragment of gad, each at its position: at
// of its offset in the fragment (pos when it has none).
func subErrors(pos source.Pos, err error, at func(off int) source.Pos) (out []htmlSubError) {
	var list gadparser.ErrorList
	if errors.As(err, &list) && len(list) > 0 {
		for _, e := range list {
			p := pos
			if e.Pos.IsValid() {
				p = at(e.Pos.Offset)
			}
			out = append(out, htmlSubError{p, tokenWords.Replace(e.Msg)})
		}
		return
	}
	return []htmlSubError{{pos, err.Error()}}
}

// expr is the expression s at pos, its errors the parser's.
func (p *Parser) expr(s string, pos source.Pos) gnode.Expr {
	expr, errs := parseExprStrErr(s, pos)
	for _, e := range errs {
		p.Error(e.pos, e.msg)
	}
	return expr
}

func compCallFuncExpr(name string, pos source.Pos) gnode.Expr {
	if strings.Contains(name, ".") {
		return parseExprStr(name, pos)
	}
	return gnode.EIdent(strings.ReplaceAll(name, "-", "__"), pos)
}

func splitTopLevelArgs(s string) []string {
	var (
		parts   []string
		start   int
		depth   int
		quote   byte
		escaped bool
	)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			quote = c
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		case ',', ';':
			if depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, s[start:])
	return parts
}

func topLevelAssignIndex(s string) int {
	var (
		depth   int
		quote   byte
		escaped bool
	)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			quote = c
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		case '=':
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func callEnd(call *gadxnode.CompCallStmt) source.Pos {
	if len(call.SlotPass) > 0 {
		return call.SlotPass[len(call.SlotPass)-1].End()
	}
	return call.Pos()
}

func matchEnd(s *gadxnode.MatchStmt) source.Pos {
	if len(s.Default) > 0 {
		return s.Default[len(s.Default)-1].End()
	}
	if len(s.Cases) > 0 {
		last := s.Cases[len(s.Cases)-1]
		if len(last.Body) > 0 {
			return last.Body[len(last.Body)-1].End()
		}
	}
	return s.Pos()
}

func bodyEndIf(s *gadxnode.IfStmt) source.Pos {
	if len(s.Else) > 0 {
		return s.Else[len(s.Else)-1].End()
	}
	if len(s.ElseIfs) > 0 {
		last := s.ElseIfs[len(s.ElseIfs)-1]
		if len(last.Body) > 0 {
			return last.Body[len(last.Body)-1].End()
		}
	}
	if len(s.Body) > 0 {
		return s.Body[len(s.Body)-1].End()
	}
	return s.Pos()
}

func bodyEndFor(s *gadxnode.ForStmt) source.Pos {
	if len(s.Else) > 0 {
		return s.Else[len(s.Else)-1].End()
	}
	if len(s.Body) > 0 {
		return s.Body[len(s.Body)-1].End()
	}
	return s.Pos()
}

// sameLine reports whether two positions fall on the same source line.
func (p *Parser) sameLine(a, b source.Pos) bool {
	if p.file == nil {
		return true
	}
	pa, erra := p.file.Position(a)
	pb, errb := p.file.Position(b)
	if erra != nil || errb != nil {
		return true
	}
	return pa.Line == pb.Line
}
