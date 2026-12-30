package pluginsync

import (
	"encoding/json"
	"sort"
	"strings"
)

// tmRule is a TextMate grammar rule (a subset: match or begin/end with a name).
type tmRule struct {
	Name          string           `json:"name,omitempty"`
	ContentName   string           `json:"contentName,omitempty"`
	Match         string           `json:"match,omitempty"`
	Begin         string           `json:"begin,omitempty"`
	End           string           `json:"end,omitempty"`
	Include       string           `json:"include,omitempty"`
	Patterns      []tmRule         `json:"patterns,omitempty"`
	Captures      map[string]tmCap `json:"captures,omitempty"`
	BeginCaptures map[string]tmCap `json:"beginCaptures,omitempty"`
	EndCaptures   map[string]tmCap `json:"endCaptures,omitempty"`
}

type tmCap struct {
	Name string `json:"name"`
}

// tmGrammar is the top-level TextMate grammar document.
type tmGrammar struct {
	Schema     string            `json:"$schema,omitempty"`
	Name       string            `json:"name"`
	ScopeName  string            `json:"scopeName"`
	Patterns   []tmRule          `json:"patterns"`
	Repository map[string]tmRule `json:"repository"`
}

// wordRegex builds a `\b(?:a|b|c)\b` alternation, longest-first so multi-char
// keywords (e.g. defer_ok) win over their prefixes.
func wordRegex(words []string) string {
	sorted := append([]string(nil), words...)
	// Longest first (so a longer word wins over its prefix), then alphabetical:
	// a total order, so the generated grammar is identical on every run — the
	// words come from a map, and an order varying between runs left the
	// gad-textmate submodule dirty after each build.
	sort.Slice(sorted, func(i, j int) bool {
		if len(sorted[i]) != len(sorted[j]) {
			return len(sorted[i]) > len(sorted[j])
		}
		return sorted[i] < sorted[j]
	})
	return `\b(?:` + strings.Join(sorted, "|") + `)\b`
}

// typeRegion is the rule of a `<…>` of types opened by begin, whose `<` is the
// group 1 or, with no group, the whole match.
func typeRegion(begin string) tmRule {
	open := "0"
	if strings.Contains(begin, "(<)") {
		open = "1"
	}
	return tmRule{
		Name:          "meta.type.gad",
		Begin:         begin,
		End:           `>`,
		BeginCaptures: map[string]tmCap{open: {Name: "punctuation.definition.type.begin.gad"}},
		EndCaptures:   map[string]tmCap{"0": {Name: "punctuation.definition.type.end.gad"}},
		Patterns:      []tmRule{{Include: "#typeNames"}},
	}
}

// TextMateGrammar generates the Gad TextMate grammar (source.gad) from the
// current language vocabulary, for the VS Code extension's syntax highlighting.
func TextMateGrammar() ([]byte, error) {
	lang := Extract()

	// class/mixin/interface are CONTEXTUAL keywords: the parser reserves them
	// only in declaration position (`class [NAME] {`, `mixin [NAME] {`,
	// `interface {`/`[`/`NAME {`) and treats them as ordinary identifiers
	// everywhere else (parameter names, variables, keys). Pull them out of the
	// general keyword rule and highlight them as keywords only when a
	// declaration body follows (mirroring isDeclBodyStart / isInterfaceDeclStart),
	// so `fn(class)`, `x.mixin`, `{interface: 1}` stay un-keyworded.
	contextualDecl := map[string]bool{"class": true, "mixin": true, "interface": true}
	plainKeywords := make([]string, 0, len(lang.Keywords))
	for _, k := range lang.Keywords {
		if !contextualDecl[k] {
			plainKeywords = append(plainKeywords, k)
		}
	}

	repo := map[string]tmRule{
		"comments": {Patterns: []tmRule{
			// Doc comments first so `/**`/`/***`/`///` are not read as ordinary
			// `/*`/`//` comments. A block doc ends at a fence (`**/` / `***/`) that
			// finishes a line (`\s*$`), so a single-line `/** foo **/` closes on its
			// own line while inline `**bold**` / `***hr***` and an embedded `***/` in
			// the middle of the doc text (e.g. mentioning the `/*** … ***/` form) do
			// NOT close it early. `///` is a single-line doc.
			//
			// The scope name starts with `comment.documentation` on purpose: the
			// IntelliJ TextMate integration maps that prefix to the shared DOC_COMMENT
			// color key (`comment.line`/`comment.block` map to the ordinary comment
			// colors), so a user can color Gad doc comments by setting the IDE's "Doc
			// Comment" color. VS Code themes still see the `comment` root; the Gad
			// extension's configurationDefaults tint these scopes.
			//
			// The block body does NOT embed `text.html.markdown`. Its paragraph is a
			// `begin`/`while` block anchored with `\G`, and IntelliJ's TextMate engine
			// mishandles a `while`-based child nested inside a `begin`/`end` parent —
			// on some doc bodies (e.g. a line after a `[link](x)`) the closing `**/`
			// and the lines before it lost the doc-comment scope and rendered as plain
			// code (vscode-textmate tokenizes it fine, but the editors shipping this
			// grammar do not). Instead `#docmarkup` re-adds a self-contained subset of
			// inline Markdown as single-line `match` rules (no `begin`/`while`), which
			// every TextMate engine handles: `**bold**`, `*italic*`, `` `code` ``,
			// headings and `[links]`. Plain text keeps the doc-comment scope.
			{
				Name:     "comment.documentation.block.gad",
				Begin:    `/\*\*\*`,
				End:      `\*\*\*/\s*$`,
				Patterns: []tmRule{{Include: "#docmarkup"}},
			},
			{
				Name:     "comment.documentation.block.gad",
				Begin:    `/\*\*`,
				End:      `\*\*/\s*$`,
				Patterns: []tmRule{{Include: "#docmarkup"}},
			},
			// A `///` line doc is a single line; block docs close at a fence that
			// finishes a line. Neither embeds the Markdown grammar (see #docmarkup).
			{Name: "comment.documentation.line.gad", Match: `///(?!/).*$`},
			{Name: "comment.line.double-slash.gad", Match: `//.*$`},
			{Name: "comment.block.gad", Begin: `/\*`, End: `\*/`},
		}},
		// A self-contained subset of inline Markdown for doc-comment bodies, as
		// single-line `match` rules only (no `begin`/`while` — those break IntelliJ's
		// TextMate engine when nested in the doc block; see the "comments" note).
		// Order matters: `code` first so `*`/`_` inside it are literal, then bold
		// before italic so `**x**` is bold, not two italics. Emphasis is
		// word-boundary guarded so prose like `a*b` or `some_id` is not styled, and
		// the fence `**/` can never match (it needs a closing `**`/`_` with a
		// non-space before it). Scopes mirror `text.html.markdown` so editors color
		// them as they do Markdown elsewhere.
		"docmarkup": {Patterns: []tmRule{
			{Name: "markup.inline.raw.string.gad", Match: "`[^`\\n]+`"},
			{Name: "markup.bold.gad", Match: `\*\*(?=\S)[^*\n]+?(?<=\S)\*\*`},
			{Name: "markup.bold.gad", Match: `(?<![\w])__(?=\S)[^_\n]+?(?<=\S)__(?![\w])`},
			{Name: "markup.italic.gad", Match: `(?:^|(?<=[\s(]))\*(?=\S)[^*\n]+?(?<=\S)\*(?=[\s).,;:!?]|$)`},
			{Name: "markup.italic.gad", Match: `(?<![\w])_(?=\S)[^_\n]+?(?<=\S)_(?![\w])`},
			{Name: "markup.heading.gad", Match: `^\s*#{1,6}\s+.*$`},
			{Match: `(\[)([^\]\n]+)(\])(\()([^)\n]+)(\))`, Captures: map[string]tmCap{
				"2": {Name: "string.other.link.title.gad"},
				"5": {Name: "markup.underline.link.gad"},
			}},
		}},
		"strings": {Patterns: []tmRule{
			// Interpolated strings (`#`-prefixed): a `{ … }` island embeds a Gad
			// expression, highlighted via `#interpolation` (which includes $self).
			// These must precede the plain forms so the leading `#` is consumed.
			// Cooked forms (`#"…"`, `#"""…"""`) honor escapes, including the `\{` /
			// `\}` delimiter escapes, so `\{` is an escape, not an island start.
			{Name: "string.quoted.triple.interpolated.gad", Begin: `#"""`, End: `"""`, Patterns: []tmRule{
				{Name: "constant.character.escape.gad", Match: `\\.`},
				{Include: "#interpolation"},
			}},
			{Name: "string.quoted.double.interpolated.gad", Begin: `#"`, End: `"`, Patterns: []tmRule{
				{Name: "constant.character.escape.gad", Match: `\\.`},
				{Include: "#interpolation"},
			}},
			// Raw interpolated form (`#`…``) is verbatim: no escapes, so every
			// unescaped `{` opens an island (there is no `\{` escape here).
			{Name: "string.quoted.raw.interpolated.gad", Begin: "#`", End: "`", Patterns: []tmRule{
				{Include: "#interpolation"},
			}},
			// Symbols — string literals with a leading `#` and no quotes: `#name`
			// (`#` + identifier) and `#( … )` (any text up to `)`, with `\)` as the
			// only escape). They follow the `#"`/`#`+backtick interpolated forms above so
			// those keep winning, and skip a `#gad:` config line. The conventional
			// `constant.other.symbol` scope makes themes color them as symbols.
			{
				Name:          "constant.other.symbol.delimited.gad",
				Begin:         `#\(`,
				End:           `\)`,
				BeginCaptures: map[string]tmCap{"0": {Name: "punctuation.definition.symbol.begin.gad"}},
				EndCaptures:   map[string]tmCap{"0": {Name: "punctuation.definition.symbol.end.gad"}},
				Patterns:      []tmRule{{Name: "constant.character.escape.gad", Match: `\\\)`}},
			},
			{
				Match: `(#)(?!gad\s?:)([A-Za-z_]\w*)`,
				Name:  "constant.other.symbol.gad",
				Captures: map[string]tmCap{
					"1": {Name: "punctuation.definition.symbol.gad"},
				},
			},
			// Plain (non-interpolated) strings.
			{Name: "string.quoted.triple.gad", Begin: `"""`, End: `"""`},
			{Name: "string.quoted.raw.gad", Begin: "```", End: "```"},
			{Name: "string.quoted.double.gad", Begin: `[bh]?"`, End: `"`, Patterns: []tmRule{
				{Name: "constant.character.escape.gad", Match: `\\.`},
			}},
			{Name: "string.quoted.raw.gad", Begin: "[bh]?`", End: "`"},
			{Name: "string.quoted.single.gad", Begin: `'`, End: `'`, Patterns: []tmRule{
				{Name: "constant.character.escape.gad", Match: `\\.`},
			}},
		}},
		// A `{ … }` interpolation island inside a `#`-string. The braces are
		// embedded-section punctuation; the body is marked `meta.embedded` (so
		// TextMate hosts — VS Code and the IntelliJ TextMate engine — re-highlight
		// it as code rather than string) and matched as full Gad via $self. It
		// includes itself first so nested `{ … }` (e.g. a map/block literal in the
		// expression) balances instead of closing the island at the first `}`.
		"interpolation": {
			Name:          "meta.interpolation.gad",
			Begin:         `\{`,
			End:           `\}`,
			BeginCaptures: map[string]tmCap{"0": {Name: "punctuation.section.embedded.begin.gad"}},
			EndCaptures:   map[string]tmCap{"0": {Name: "punctuation.section.embedded.end.gad"}},
			ContentName:   "meta.embedded.gad",
			Patterns: []tmRule{
				{Include: "#interpolation"},
				{Include: "$self"},
			},
		},
		// An identifier that starts with `$` ($el; $1, a group of a class,
		// `{ … }`) is one name: matched before the numbers, so the digits of
		// `$1` are not a number.
		"dollarIdentifiers": {Patterns: []tmRule{
			{Name: "variable.other.gad", Match: `\$[\w$]*`},
		}},
		"numbers": {Patterns: []tmRule{
			{Name: "constant.numeric.gad", Match: `\b0[xX][0-9a-fA-F]+\b|\b\d+(?:\.\d+)?(?:[eE][-+]?\d+)?[uUdD]?\b`},
		}},
		// A keyword where only a name may be is a name (the parser's
		// keywordAsName): a selector (`x.if`), a key (`{if: 1}`, `(;if=1)`), an
		// optional member of an interface, a class or a contract's meta
		// (`if? any`). Matched before #keywords.
		"keywordNames": {Patterns: []tmRule{
			{Name: "variable.other.property.gad", Match: `(?<=\.)` + wordRegex(plainKeywords) + `(?!\s*\()`},
			// a key opens an item: after `{`, `(`, `[`, `;`, `,` or at a line's
			// start — `c ? true : false` keeps its keywords
			{Name: "variable.other.property.gad", Match: `(?:(?<=[{(\[;,])|^)\s*\K` + wordRegex(plainKeywords) + `(?=\s*(?::(?![:=>])|=(?![=>])))`},
			{Name: "variable.other.property.gad", Match: `(?:(?<=[{;])|^)\s*\K` + wordRegex(plainKeywords) + `(?=\?(?![?!.=]))`},
		}},
		// The inline checks (issue #22), where a statement starts: `= EXPR` (the
		// value of the statement before), `<<< text` (one line, no closer) and
		// `<<<`⏎ … ⏎`>>>` (a block of expected output).
		"checks": {Patterns: []tmRule{
			{
				Name:          "meta.check.output.block.gad",
				Begin:         `^\s*(<<<)\s*$`,
				End:           `^\s*(>>>)\s*$`,
				BeginCaptures: map[string]tmCap{"1": {Name: "keyword.other.check.gad"}},
				EndCaptures:   map[string]tmCap{"1": {Name: "keyword.other.check.gad"}},
				ContentName:   "string.unquoted.check.gad",
			},
			{
				Match: `(?:^|(?<=;))\s*(<<<) (.*)$`,
				Captures: map[string]tmCap{
					"1": {Name: "keyword.other.check.gad"},
					"2": {Name: "string.unquoted.check.gad"},
				},
			},
			{Match: `^\s*(=)(?![=>])`, Captures: map[string]tmCap{"1": {Name: "keyword.other.check.gad"}}},
		}},
		// `end` in the brackets of an index or a slice is the last index
		// (`a[end]`, `a[end-1]`, `a[1:end]`); elsewhere it closes a `begin` block.
		"indexEnd": {Patterns: []tmRule{
			{Name: "variable.language.gad", Match: `(?<=\[)\s*\bend\b|\bend\b(?=\s*[\]:+\-*/])`},
		}},
		// What a header returns, `func(…) <T>`, and a header as a type,
		// `<(…) <T>>`: the names between the `<` and the `>` are types. A `<`
		// is one of these only when its `>` closes on the line and what follows
		// may follow a header (a body, `=>`, the end of an item or of the
		// line), so a comparison (`f(x) < y`, `a < (b + c)`) stays one.
		"types": {Patterns: []tmRule{
			typeRegion(`<(?=\((?:[^()]|\([^()]*\))*\)\s*(?:<[^<>]*>)?\s*>)`),
			typeRegion(`(?<=\))\s*(<)(?=[^<>=;{}]*(?:<[^<>]*(?:<[^<>]*>[^<>]*)?>[^<>=;{}]*)*>\s*(?:$|[{,;)>\]|]|=>|=(?!=)|:=|//|/\*|begin\b))`),
		}},
		"typeNames": {Patterns: []tmRule{
			{Include: "#comments"},
			{Include: "#types"},
			{Begin: `\(`, End: `\)`, Patterns: []tmRule{{Include: "$self"}}},
			// a value named: `<tb? Table, p Point>`
			{Name: "variable.parameter.gad", Match: `\b[A-Za-z_]\w*(?=\??\s+[A-Za-z_\[*<])`},
			{Name: "support.type.gad", Match: `(?<!\.)` + wordRegex(lang.Types)},
			{Name: "constant.language.gad", Match: `\bnil\b`},
			{Name: "constant.numeric.gad", Match: `\b\d+\b`},
			{Name: "entity.name.type.gad", Match: `\b[A-Za-z_]\w*(?:\.[A-Za-z_]\w*)*`},
			{Name: "keyword.operator.gad", Match: `\.\.|\*\*?|[|?&]`},
		}},
		// A builtin type where a name of the program's cannot be: not a
		// selector (`x.str`), a key (`{str: 1}`, `(;str=1)`) nor a param's name
		// (`error str`).
		"builtinTypes": {Patterns: []tmRule{
			{Name: "variable.other.property.gad", Match: `(?:(?<=[{(\[;,])|^)\s*\K` + wordRegex(lang.Types) + `(?=\s*(?::(?![:=>])|=(?![=>])))`},
			{Name: "support.type.gad", Match: `(?<!\.)` + wordRegex(lang.Types) + `(?!\??\s+(?!(?:in|ain|or|is|if|else|begin)\b)[A-Za-z_])`},
		}},
		"keywords": {Patterns: []tmRule{
			{Name: "keyword.control.gad", Match: wordRegex(plainKeywords)},
			// `new(…)`: a value of the type of where it is, and the constructor
			// of a class; `new` without its `(` is a name.
			{Name: "keyword.operator.new.gad", Match: `(?<!\.)\bnew\b(?=\s*\()`},
			// Contextual declaration keywords: `class`/`mixin` before `{` or a
			// `NAME {` body, `interface` also before `[` (an array interface,
			// `interface [] { … }` / `interface NAME [] …`).
			{Name: "keyword.control.gad", Match: `\b(?:class|mixin)\b(?=\s*\{|\s+[A-Za-z_]\w*\s*\{)`},
			// `example [NAME] { … }` (issue #22): a keyword only before its body
			{Name: "keyword.control.gad", Match: `\bexample\b(?=\s*\{|\s+[A-Za-z_]\w*\s*\{)`},
			// `contract [NAME] { … }`: a keyword only before its body
			{Name: "keyword.control.gad", Match: `\bcontract\b(?=\s*\{|\s+[A-Za-z_]\w*\s*\{)`},
			{Name: "keyword.control.gad", Match: `\binterface\b(?=\s*[\{\[]|\s+[A-Za-z_]\w*\s*[\{\[])`},
			// `type` is contextual too: a keyword only in its declaration/expression
			// forms — a type union `type <T1|T2>` / `type NAME <…>`, a marker type
			// `type [NAME] { … }`, a typed array type `type NAME []…` (its levels
			// sized too, `type pair [2]str`) and an array type value `type [2]int`
			// — and an ordinary identifier elsewhere (`x.type`, `type := 1`,
			// `{type: 1}`, `type[0]`).
			// `type [NAME] dict[…]` — a typed dict type (issue #19)
			{Name: "keyword.control.gad", Match: `\btype\b(?=\s+(?:[A-Za-z_]\w*\s+)?(?:dict|keyValueArray)\b)`},
			{Name: "keyword.control.gad", Match: `\btype\b(?=\s*[<{]|\s+\[|\s+[A-Za-z_]\w*\s*(?:[{<]|\[\s*\]|\[[^\]\n]+\]\s*[\[A-Za-z_<{]))`},
			{Name: "constant.language.gad", Match: wordRegex(lang.Atoms)},
			{Name: "constant.language.gad", Match: wordRegex(lang.Constants)},
			{Name: "support.function.gad", Match: wordRegex(lang.Builtins)},
		}},
		// A `[k=v, …]` metadata block: a key-value array written between a doc
		// comment and the declaration or member it annotates (`[db=(;primary_key)]`
		// above a field). It is recognized on its own at the start of a line, when
		// the bracket opens with a key followed by `=`, `,` or `]` (a flag) — an
		// array literal statement (`[f(x), 2]`) does not look like that. The keys
		// are attribute names; values are ordinary Gad (strings, numbers, nested
		// `(;…)`/`[…]`, which balance so an inner `]` does not close the block).
		"metadata": {
			Name:          "meta.annotation.metadata.gad",
			Begin:         `^\s*(\[)(?=\s*[A-Za-z_]\w*\s*(?:=(?!=)|,|\]))`,
			End:           `\]`,
			BeginCaptures: map[string]tmCap{"1": {Name: "punctuation.definition.annotation.begin.gad"}},
			EndCaptures:   map[string]tmCap{"0": {Name: "punctuation.definition.annotation.end.gad"}},
			Patterns: []tmRule{
				{
					Match:    `(?:(?<=\[)|(?<=,))\s*([A-Za-z_]\w*)(?=\s*(?:=(?!=)|,|\]))`,
					Captures: map[string]tmCap{"1": {Name: "entity.other.attribute-name.gad"}},
				},
				{Begin: `\[`, End: `\]`, Patterns: []tmRule{{Include: "$self"}}},
				{Begin: `\(`, End: `\)`, Patterns: []tmRule{{Include: "$self"}}},
				{Include: "$self"},
			},
		},
		"specials": {Patterns: []tmRule{
			// @-prefixed specials (@args, @module, @main, …).
			{Name: "variable.language.gad", Match: `@[A-Za-z_$][\w$]*`},
		}},
		"operators": {Patterns: []tmRule{
			// `::>` (converting cast) before `::` (checked cast) and `:>` so the longer
			// operator wins; `**` covers both the power operator and an interface
			// `**rest` member.
			{Name: "keyword.operator.gad", Match: `\|>|\.\||\.(?:===|!==|<<<|>>>|==|!=|<=|>=|<<|>>|\*\*|&\^|%%|[-+*/%&^<>])|::>|::|:>|\?\?=?|\?!=?|!\?=?|\.\.|=>|:=|\|\||&&|\*\*=?|<<<?=?|>>>?=?|&\^=?|%%=?|===?|!==?|[-+*/%&|^!<>=]=?|[~?:]`},
		}},
	}

	g := tmGrammar{
		Schema:    "https://raw.githubusercontent.com/martinring/tmlanguage/master/tmlanguage.json",
		Name:      "Gad",
		ScopeName: "source.gad",
		Patterns: []tmRule{
			{Include: "#comments"},
			{Include: "#checks"},
			{Include: "#metadata"},
			{Include: "#strings"},
			{Include: "#dollarIdentifiers"},
			{Include: "#numbers"},
			{Include: "#keywordNames"},
			{Include: "#indexEnd"},
			{Include: "#types"},
			{Include: "#builtinTypes"},
			{Include: "#keywords"},
			{Include: "#specials"},
			{Include: "#operators"},
		},
		Repository: repo,
	}
	return json.MarshalIndent(g, "", "  ")
}
