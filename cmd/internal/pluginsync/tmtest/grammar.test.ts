// TextMate tokenization tests for the Gad grammar, run against the real
// vscode-textmate + Oniguruma engine — the same stack VS Code and the IntelliJ
// TextMate bundle use — so what we assert here is what editors actually render.
//
// The grammar is generated from the Gad vocabulary by the sibling Go package
// (cmd/internal/pluginsync, via `go run ./cmd/update-vscode-plugin -print`); this
// test consumes that generator output directly, so it guards the highlighting
// contract at its source of truth rather than a committed copy that could drift.
//
// Run with `bun test` here, or `make grammar-test` from the repo root.
import { test, expect, beforeAll } from "bun:test";
import fs from "node:fs";
import path from "node:path";
import { Registry, type IGrammar } from "vscode-textmate";
import * as oniguruma from "vscode-oniguruma";

// repo root is four levels up: tmtest → pluginsync → internal → cmd → root.
const repoRoot = path.resolve(import.meta.dir, "../../../..");

/** The exact grammar the generator emits (not the committed extension copy). */
function generateGrammar(): unknown {
  const r = Bun.spawnSync(
    ["go", "run", "./cmd/update-vscode-plugin", "-print"],
    { cwd: repoRoot, stdout: "pipe", stderr: "pipe" },
  );
  if (r.exitCode !== 0) {
    throw new Error(`grammar generator failed:\n${r.stderr.toString()}`);
  }
  return JSON.parse(r.stdout.toString());
}

let grammar: IGrammar;

beforeAll(async () => {
  const onigWasm = path.join(
    path.dirname(require.resolve("vscode-oniguruma")),
    "onig.wasm",
  );
  await oniguruma.loadWASM(fs.readFileSync(onigWasm).buffer);
  const onigLib = Promise.resolve({
    createOnigScanner: (s: string[]) => new oniguruma.OnigScanner(s),
    createOnigString: (s: string) => new oniguruma.OnigString(s),
  });
  const raw = generateGrammar();
  const registry = new Registry({
    onigLib,
    loadGrammar: async (scope) => (scope === "source.gad" ? (raw as any) : null),
  });
  const g = await registry.loadGrammar("source.gad");
  if (!g) throw new Error("failed to load source.gad grammar");
  grammar = g;
});

/** Tokenize one line into `{ text, scopes }` entries. */
function tokenize(line: string): { text: string; scopes: string[] }[] {
  const r = grammar.tokenizeLine(line, null);
  return r.tokens.map((t) => ({
    text: line.slice(t.startIndex, t.endIndex),
    scopes: t.scopes,
  }));
}

/** Scopes of the first token whose trimmed text equals `needle`. */
function scopesOf(line: string, needle: string): string[] {
  const tok = tokenize(line).find((t) => t.text.trim() === needle);
  if (!tok) throw new Error(`no token ${JSON.stringify(needle)} in ${JSON.stringify(line)}`);
  return tok.scopes;
}

test("cooked double interpolation highlights the embedded expression", () => {
  const line = 'x := #"a { x + 1 } b"';
  expect(scopesOf(line, "a")).toContain("string.quoted.double.interpolated.gad");
  expect(scopesOf(line, "{")).toContain("punctuation.section.embedded.begin.gad");
  expect(scopesOf(line, "}")).toContain("punctuation.section.embedded.end.gad");
  // The body is real Gad: it is marked meta.embedded (so hosts re-highlight it as
  // code, not string) and operators/numbers get their code scopes.
  expect(scopesOf(line, "+")).toContain("meta.embedded.gad");
  expect(scopesOf(line, "+")).toContain("keyword.operator.gad");
  expect(scopesOf(line, "1")).toContain("constant.numeric.gad");
  expect(scopesOf(line, "1")).toContain("meta.interpolation.gad");
});

test("triple and raw interpolated forms embed expressions too", () => {
  const triple = 'z := #"""t { x } e"""';
  expect(scopesOf(triple, "t")).toContain("string.quoted.triple.interpolated.gad");
  expect(scopesOf(triple, "{")).toContain("meta.interpolation.gad");

  const raw = "y := #`r { x } e`";
  expect(scopesOf(raw, "r")).toContain("string.quoted.raw.interpolated.gad");
  expect(scopesOf(raw, "{")).toContain("punctuation.section.embedded.begin.gad");
});

test("cooked forms keep \\{ and \\} as escapes, not island starts", () => {
  const line = 'w := #"esc \\{ keep \\} then { x }"';
  const esc = tokenize(line).find((t) => t.text === "\\{");
  expect(esc?.scopes).toContain("constant.character.escape.gad");
  expect(esc?.scopes).not.toContain("meta.interpolation.gad");
  // The genuine, unescaped island still opens.
  expect(scopesOf(line, "{")).toContain("meta.interpolation.gad");
});

test("plain (non-#) strings do not interpolate braces", () => {
  const line = 'p := "plain { not code } here"';
  for (const t of tokenize(line)) {
    expect(t.scopes).not.toContain("meta.interpolation.gad");
    expect(t.scopes).not.toContain("string.quoted.double.interpolated.gad");
  }
});

test("nested braces balance and do not leak past the island", () => {
  const line = 'm := #"n { {a: 1} } tail"';
  const tail = tokenize(line).find((t) => t.text.includes("tail"));
  expect(tail?.scopes).toContain("string.quoted.double.interpolated.gad");
  expect(tail?.scopes).not.toContain("meta.interpolation.gad");
});

test("a `///` doc comment does not bleed into the next line (interpolation)", () => {
  // Regression: `///` embedding the Markdown grammar continued a paragraph
  // across lines, so the interpolated string on the next line lost its scopes
  // until a blank line. Tokenize line-by-line threading the rule stack.
  const doc = "/// := declares; = reassigns an existing binding.";
  const code = 'greeting := #"{name} is a fast language."';

  let r = grammar.tokenizeLine(doc, null);
  // the comment line is a doc comment
  expect(r.tokens.some((t) => t.scopes.some((s) => s.includes("comment.documentation.line.gad")))).toBe(true);

  // the NEXT line, with the doc's end-of-line rule stack, is code — the string
  // interpolates and is not swallowed by the comment/markdown.
  const next = grammar.tokenizeLine(code, r.ruleStack);
  const toks = next.tokens.map((t) => ({ text: code.slice(t.startIndex, t.endIndex), scopes: t.scopes }));
  const str = toks.find((t) => t.text.includes("is a fast"));
  expect(str, `no string token in ${JSON.stringify(toks)}`).toBeDefined();
  expect(str!.scopes.some((s) => s.includes("string.quoted"))).toBe(true);
  // and it must NOT be inside a comment/markdown embed leaked from the line above
  expect(next.tokens.some((t) => t.scopes.some((s) => s.includes("comment") || s.includes("markdown")))).toBe(false);
});

test("a single-line `/** x **/` block doc closes on its own line", () => {
  const doc = "/** the name **/";
  const code = 'greeting := #"{name} v1"';
  let r = grammar.tokenizeLine(doc, null);
  // the line IS a doc comment (not the plain `/* */` fallback) …
  expect(r.tokens.some((t) => t.scopes.some((s) => s.includes("comment.documentation.block.gad")))).toBe(true);
  // … and it closes here — the block-doc end must match `**/` at end of line, not
  // only a fence alone on its own line, or a single-line doc would never close.
  const next = grammar.tokenizeLine(code, r.ruleStack);
  expect(next.tokens.some((t) => t.scopes.some((s) => s.includes("comment") || s.includes("markdown")))).toBe(false);
});

test("an embedded `***/` in block-doc prose does not close the doc early", () => {
  // The doc text mentions the `/*** … ***/` fence form; the `***/` is mid-line, so
  // the end (`**/` at end of line) must not fire until the real fence line.
  const lines = [
    "/**",
    "wrapping a `/*** … ***/` root comment, like this one.",
    "**/",
    "export PI = 3.14",
  ];
  let stack: any = null;
  const scoped = lines.map((ln) => {
    const r = grammar.tokenizeLine(ln, stack);
    stack = r.ruleStack;
    return r.tokens.map((t) => ({ text: ln.slice(t.startIndex, t.endIndex), scopes: t.scopes }));
  });
  // the prose line stays entirely inside the doc-comment body
  expect(scoped[1].every((t) => t.scopes.some((s) => s.includes("comment.documentation.block.gad")))).toBe(true);
  // and the code after the closing fence is real code, not leaked comment
  const code = scoped[3];
  expect(code.some((t) => t.scopes.some((s) => s.includes("keyword.control.gad")))).toBe(true);
  expect(code.some((t) => t.scopes.some((s) => s.includes("comment")))).toBe(false);
});

test("a `[link](x)` then another line inside a block doc keeps the doc scope", () => {
  // Regression for the IntelliJ breakage: with the Markdown grammar embedded, a
  // body line after a `[link](url)` (and the closing `**/`) lost the doc-comment
  // scope in IntelliJ's engine. With no embed the whole body is uniformly scoped.
  const lines = ["/**", "See [Templates](template.gad).", "abc", "**/", "export X = 1"];
  let stack: any = null;
  const scoped = lines.map((ln) => {
    const r = grammar.tokenizeLine(ln, stack);
    stack = r.ruleStack;
    return r.tokens.map((t) => ({ text: ln.slice(t.startIndex, t.endIndex), scopes: t.scopes }));
  });
  // every line from `/**` through the closing `**/` is doc-comment scoped
  for (let i = 0; i <= 3; i++) {
    expect(scoped[i].every((t) => t.scopes.some((s) => s.includes("comment.documentation.block.gad")))).toBe(true);
  }
  // and the line after `**/` is code
  expect(scoped[4].some((t) => t.scopes.some((s) => s.includes("keyword.control.gad")))).toBe(true);
  expect(scoped[4].some((t) => t.scopes.some((s) => s.includes("comment")))).toBe(false);
});

test("doc-comment body styles inline Markdown (#docmarkup), guarded", () => {
  const lines = [
    "/**",
    "Some **bold** and *italic* and `code` here.",
    "use a*b and c*d in prose",
    "**/",
  ];
  let stack: any = null;
  const scoped = lines.map((ln) => {
    const r = grammar.tokenizeLine(ln, stack);
    stack = r.ruleStack;
    return r.tokens.map((t) => ({ text: ln.slice(t.startIndex, t.endIndex), scopes: t.scopes }));
  });
  const find = (i: number, text: string) => scoped[i].find((t) => t.text === text);
  // inline markup carries its markup scope AND stays nested in the doc comment
  expect(find(1, "**bold**")!.scopes.some((s) => s.includes("markup.bold.gad"))).toBe(true);
  expect(find(1, "*italic*")!.scopes.some((s) => s.includes("markup.italic.gad"))).toBe(true);
  expect(find(1, "`code`")!.scopes.some((s) => s.includes("markup.inline.raw"))).toBe(true);
  expect(find(1, "**bold**")!.scopes.some((s) => s.includes("comment.documentation.block.gad"))).toBe(true);
  // prose `a*b`/`c*d` must NOT be italicized (word-boundary guard)
  expect(scoped[2].some((t) => t.scopes.some((s) => s.includes("markup.italic")))).toBe(false);
  // the fence still closes, not consumed by an emphasis rule
  expect(scoped[3][0].scopes[scoped[3][0].scopes.length - 1]).toContain("comment.documentation.block.gad");
});

test("the casts `:>` and `::>` are one operator token each", () => {
  for (const op of [":>", "::>"]) {
    const toks = tokenize(`x := a ${op} T`);
    const tok = toks.find((t) => t.text === op);
    expect(tok, `no ${op} token in ${JSON.stringify(toks.map((t) => t.text))}`).toBeDefined();
    expect(tok!.scopes.some((s) => s.includes("keyword.operator.gad"))).toBe(true);
  }
  // `::` still tokenizes on its own.
  expect(tokenize("x := a :: T").find((t) => t.text === "::")).toBeDefined();
});

test("`?!` / `?!=` (no-coalescing) and `!?` / `!?=` are one operator token each", () => {
  for (const op of ["?!", "?!=", "!?", "!?="]) {
    const toks = tokenize(`x := a ${op} b`);
    const tok = toks.find((t) => t.text === op);
    expect(tok, `no ${op} token in ${JSON.stringify(toks.map((t) => t.text))}`).toBeDefined();
    expect(tok!.scopes.some((s) => s.includes("keyword.operator.gad"))).toBe(true);
  }
});

test("`mixin` is a control keyword in decl position and `Mixin` a builtin", () => {
  // `mixin` is contextual: a keyword only before a `{ … }` body; `Mixin` is the
  // global builtin it lowers to.
  expect(scopesOf("mixin A {}", "mixin").some((s) => s.includes("keyword.control.gad"))).toBe(true);
  expect(scopesOf("M := Mixin(\"A\")", "Mixin").some((s) => s.includes("support.function.gad"))).toBe(true);
  // `use` is a contextual identifier (not reserved), so no `use` token is ever
  // scoped as a control keyword (it is absent from the grammar's keyword list).
  const useToks = tokenize("class C { use A }").filter((t) => t.text.trim() === "use");
  expect(useToks.every((t) => !t.scopes.some((s) => s.includes("keyword.control.gad")))).toBe(true);
});

/**
 * True when `needle` falls inside a `keyword.control`-scoped token. Plain
 * identifiers carry no scope, so vscode-textmate merges them with the
 * surrounding text into one unscoped token (e.g. `f(class)` is a single token);
 * checking scope containment works whether or not the keyword is its own token.
 */
function isKeyword(line: string, needle: string): boolean {
  return tokenize(line).some(
    (t) => t.text.includes(needle) && t.scopes.some((s) => s.includes("keyword.control.gad")),
  );
}

test("class/mixin/interface are contextual: keywords only in declaration position", () => {
  // Declaration position → keyword.
  expect(isKeyword("class {}", "class")).toBe(true);
  expect(isKeyword("C := class Point {}", "class")).toBe(true);
  expect(isKeyword("mixin {}", "mixin")).toBe(true);
  expect(isKeyword("mixin M {}", "mixin")).toBe(true);
  expect(isKeyword("interface {}", "interface")).toBe(true);
  expect(isKeyword("I := interface Shape {}", "interface")).toBe(true);
  // array interfaces: the `[]` follows the name (`interface P [] …`), anonymous
  // `interface [] …`, the long form `[] interface { … }` and element types.
  expect(isKeyword("interface Points [] {}", "interface")).toBe(true);
  expect(isKeyword("x := interface [] { a }", "interface")).toBe(true);
  expect(isKeyword("interface nums []<int|uint>", "interface")).toBe(true);
  expect(isKeyword("interface users [] interface { name }", "interface")).toBe(true);

  // Identifier position (parameter, selector, dict key, variable) → NOT a keyword.
  expect(isKeyword("f(class)", "class")).toBe(false);
  expect(isKeyword("x.mixin", "mixin")).toBe(false);
  expect(isKeyword("d := {interface: 1}", "interface")).toBe(false);
  expect(isKeyword("class := 1", "class")).toBe(false);
  // A bare reference with no following `{` is just an identifier.
  expect(isKeyword("return class", "class")).toBe(false);
});

test("`contract` is contextual: a keyword only before `NAME {`", () => {
  expect(isKeyword("contract TField { target any }", "contract")).toBe(true);
  expect(isKeyword("export contract T { meta { a? int } }", "contract")).toBe(true);
  expect(isKeyword("const x = contract { target any }", "contract")).toBe(true);
  expect(isKeyword("contract := 1", "contract")).toBe(false);
  expect(isKeyword("x.contract", "contract")).toBe(false);
});

test("`type` is contextual: a keyword only in its declaration/expression forms", () => {
  // type union, marker type, typed array type (all shapes), and export.
  expect(isKeyword("type num <int|uint>", "type")).toBe(true);
  expect(isKeyword("x := type <int|str>", "type")).toBe(true);
  expect(isKeyword("type Marker { call() { return 1 } }", "type")).toBe(true);
  expect(isKeyword("type numerics []<int|float>", "type")).toBe(true);
  expect(isKeyword("type ints []int", "type")).toBe(true);
  expect(isKeyword("type users []{ name; id }", "type")).toBe(true);
  expect(isKeyword("type users [] interface { name; id }", "type")).toBe(true);
  expect(isKeyword("export type ints []int", "type")).toBe(true);
  // sized levels, and an array type value
  expect(isKeyword("type pair [2]str", "type")).toBe(true);
  expect(isKeyword("type options [..5][2]str", "type")).toBe(true);
  expect(isKeyword("const t = type [2..3][2]str", "type")).toBe(true);
  expect(isKeyword("x := typeName(type []int)", "type")).toBe(true);

  // an ordinary identifier elsewhere.
  expect(isKeyword("x.type", "type")).toBe(false);
  expect(isKeyword("type := 1", "type")).toBe(false);
  expect(isKeyword("d := {type: 1}", "type")).toBe(false);
  expect(isKeyword("f(type)", "type")).toBe(false);
  expect(isKeyword("x := type[0]", "type")).toBe(false);
  expect(isKeyword("type x[0]", "type")).toBe(false);
});

test("a `[k=v, …]` metadata block is an annotation with attribute-name keys", () => {
  const line = '[db=(;primary_key), tags=["a", "b"], ro]';
  const toks = tokenize(line);
  // the whole block is annotated, delimited by annotation punctuation
  expect(toks.every((t) => t.scopes.includes("meta.annotation.metadata.gad"))).toBe(true);
  expect(toks[0].scopes).toContain("punctuation.definition.annotation.begin.gad");
  expect(toks[toks.length - 1].scopes).toContain("punctuation.definition.annotation.end.gad");
  // keys (and a bare flag) are attribute names; values keep their own scopes
  for (const k of ["db", "tags", "ro"]) {
    expect(scopesOf(line, k)).toContain("entity.other.attribute-name.gad");
  }
  expect(scopesOf(line, "a")).toContain("string.quoted.double.gad");
  // the inner `]` of `["a", "b"]` does not close the block early
  expect(tokenize(line).filter((t) => t.scopes.includes("punctuation.definition.annotation.end.gad")).length).toBe(1);

  // indented (a member's metadata) and followed by code on the next line
  const lines = ["  [route=\"/sum\"]", "  sum() => 0"];
  let stack: any = null;
  const scoped = lines.map((ln) => {
    const r = grammar.tokenizeLine(ln, stack);
    stack = r.ruleStack;
    return r.tokens.map((t) => ({ text: ln.slice(t.startIndex, t.endIndex), scopes: t.scopes }));
  });
  expect(scoped[0].find((t) => t.text === "route")!.scopes).toContain("entity.other.attribute-name.gad");
  expect(scoped[1].some((t) => t.scopes.includes("meta.annotation.metadata.gad"))).toBe(false);
});

test("an array literal is not mistaken for a metadata block", () => {
  for (const line of ["[1, 2]", "[f(x), y]", "x := [a, b]", "return [a=1]"]) {
    expect(tokenize(line).some((t) => t.scopes.includes("meta.annotation.metadata.gad"))).toBe(false);
  }
});

test("symbols `#name` / `#( … )` are symbol constants", () => {
  // `#` + identifier
  const a = "x := #primary_key";
  expect(scopesOf(a, "primary_key")).toContain("constant.other.symbol.gad");
  expect(scopesOf(a, "#")).toContain("punctuation.definition.symbol.gad");
  // `#( … )`: any text up to `)`, `\)` escaped, delimiters punctuated
  const b = "y := #(with spaces \\) here)";
  const toks = tokenize(b);
  expect(toks.find((t) => t.text === "#(")!.scopes).toContain("punctuation.definition.symbol.begin.gad");
  expect(toks.find((t) => t.text === "\\)")!.scopes).toContain("constant.character.escape.gad");
  expect(toks.filter((t) => t.scopes.includes("punctuation.definition.symbol.end.gad")).length).toBe(1);
  expect(toks.find((t) => t.text.includes("with spaces"))!.scopes).toContain("constant.other.symbol.delimited.gad");
  // a symbol as a dict key
  expect(scopesOf("d := {#name: 1}", "name")).toContain("constant.other.symbol.gad");
});

test("`#` + quotes stays an interpolated string, not a symbol", () => {
  for (const line of ['s := #"hi {x}"', "s := #`hi {x}`", 's := #"""hi {x}"""']) {
    expect(tokenize(line).some((t) => t.scopes.some((s) => s.startsWith("constant.other.symbol")))).toBe(false);
  }
});

test("a keyword where only a name may be is a name", () => {
  // selectors, keys, named args, optional members
  expect(isKeyword("x.if", "if")).toBe(false);
  expect(isKeyword("d := {if: 1, for: 2}", "if")).toBe(false);
  expect(isKeyword("d := {if: 1, for: 2}", "for")).toBe(false);
  expect(isKeyword("f(;if=1)", "if")).toBe(false);
  expect(isKeyword("interface I { if? any }", "if")).toBe(false);
  expect(isKeyword("    return? int", "return")).toBe(false);
  // statements and values keep their keywords
  expect(isKeyword("if x { return 1 }", "if")).toBe(true);
  expect(isKeyword("if x { return 1 }", "return")).toBe(true);
  expect(isKeyword("x := c ? true : false", "true")).toBe(false); // an atom, not a control keyword
  expect(isKeyword("for i in x {}", "for")).toBe(true);
  expect(isKeyword("x.f() else 1", "else")).toBe(true);
});

test("`end` in an index's brackets is the last index", () => {
  for (const line of ["a[end]", "a[end-1]", "a[1:end]", "a[end] = 1"]) {
    expect(scopesOf(line, "end").some((s) => s.includes("variable.language.gad"))).toBe(true);
  }
  const blockEnd = tokenize("if x begin y() end").filter((t) => t.text.includes("end"));
  expect(blockEnd.some((t) => t.scopes.some((s) => s.includes("variable.language.gad")))).toBe(false);
});

test("inline checks: `= EXPR`, `<<< text`, `<<<` … `>>>`", () => {
  expect(scopesOf("= 10", "=").some((s) => s.includes("keyword.other.check.gad"))).toBe(true);
  expect(scopesOf("<<< a\\nb", "<<<").some((s) => s.includes("keyword.other.check.gad"))).toBe(true);
  expect(scopesOf("<<< a\\nb", "a\\nb").some((s) => s.includes("string.unquoted.check.gad"))).toBe(true);
  expect(scopesOf("f();<<< done", "done").some((s) => s.includes("string.unquoted.check.gad"))).toBe(true);
  // the operators and the assignment are not checks
  expect(scopesOf("x := 1 <<< 2", "<<<").some((s) => s.includes("keyword.other.check.gad"))).toBe(false);
  expect(scopesOf("a = 1", "=").some((s) => s.includes("keyword.other.check.gad"))).toBe(false);
});

test("`example` is contextual: a keyword only before `[NAME] {`", () => {
  expect(isKeyword("example greet {", "example")).toBe(true);
  expect(isKeyword("example {", "example")).toBe(true);
  expect(isKeyword("example := 1", "example")).toBe(false);
  expect(isKeyword("x.example", "example")).toBe(false);
});

test("the pipe |> and the item by item operators .op are one operator token", () => {
  const line = "y := a .+ 1 .<= b |> sort";
  for (const op of [".+", ".<=", "|>"]) {
    expect(scopesOf(line, op)).toContain("keyword.operator.gad");
  }
  expect(scopesOf("y := a.+(1; nested)", ".+")).toContain("keyword.operator.gad");
});

test("the types a header returns, and a header as a type", () => {
  const h = "Rows := <(offset int, limit int) <array, lc.Page>>";
  expect(scopesOf(h, "int")).toContain("support.type.gad");
  expect(scopesOf(h, "array")).toContain("support.type.gad");
  expect(scopesOf(h, "lc.Page")).toContain("entity.name.type.gad");
  const f = "f := func(x? T) <tb? Table, p Point> => x";
  expect(scopesOf(f, "tb")).toContain("variable.parameter.gad");
  expect(scopesOf(f, "Table")).toContain("entity.name.type.gad");
  expect(scopesOf(f, "Point")).toContain("entity.name.type.gad");
  // every `<` closes: the body is code again
  const last = tokenize("func f() <[]T?> { return }").at(-1)!;
  expect(last.scopes).not.toContain("meta.type.gad");
});

test("a comparison is not a list of types", () => {
  for (const line of ["x := f(a) < b", "f(a) < b && c > d", "x := a <(b + c)"]) {
    expect(tokenize(line).some((t) => t.scopes.includes("meta.type.gad"))).toBe(false);
  }
});

test("`new(…)` is a keyword, `new` elsewhere a name", () => {
  expect(scopesOf("var p Page = new(; title=1)", "new")).toContain("keyword.operator.new.gad");
  for (const line of ["new := 1", "x.new(1)"]) {
    expect(tokenize(line).some((t) => t.scopes.includes("keyword.operator.new.gad"))).toBe(false);
  }
});

test("a builtin type is a type but where a name is", () => {
  expect(scopesOf("func(a str) {}", "str")).toContain("support.type.gad");
  for (const [line, name] of [["x.str", "str"], ["d := {str: 1}", "str"], ["func(error str) {}", "error"]]) {
    expect(tokenize(line).some((t) => t.text.includes(name) && t.scopes.includes("support.type.gad"))).toBe(false);
  }
});

test("the items `*Parent` and `**Expr` of an enum", () => {
  const line = "enum C { *A; c; **{k: {value: 21, meta: {label: \"L\"}}} }";
  expect(scopesOf(line, "enum")).toContain("keyword.control.gad");
  expect(scopesOf(line, "*")).toContain("keyword.operator.gad");
  expect(scopesOf(line, "**")).toContain("keyword.operator.gad");
  expect(scopesOf(line, "21")).toContain("constant.numeric.gad");
  expect(scopesOf(line, "L")).toContain("string.quoted.double.gad");
});
