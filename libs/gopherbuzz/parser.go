package buzz

import (
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/token"
	"github.com/egladman/magus/libs/gopherbuzz/types"
)

// maxParseDepth caps p.depth and so the height of every tree the parser returns.
// Every later walker recurses on that height, and a Go stack overflow is fatal.
// The annotation parser shares the cap, so it parses whole what this accepts.
const maxParseDepth = types.MaxDepth

// enter opens one level of nesting for construct, or refuses it past
// maxParseDepth. Defer leave only once enter succeeds.
func (p *parser) enter(construct string) error {
	if p.depth >= maxParseDepth {
		return p.tooDeep(construct)
	}
	p.depth++
	return nil
}

func (p *parser) leave() { p.depth-- }

// unwind closes the levels a chain loop opened, one per operator. A left-deep
// chain is then as tall on the counter as in the tree it builds.
func (p *parser) unwind(depth int) { p.depth = depth }

func (p *parser) tooDeep(construct string) error {
	t := p.peek()
	return fmt.Errorf("buzz: line %d:%d: expression nested too deeply (limit %d): %s", t.Line, t.Col, maxParseDepth, construct)
}

// parser produces a Program AST from a token stream.
type parser struct {
	// pendingExports holds names from standalone  statements, resolved
	// against the file's declarations once parsing finishes. See applyPendingExports.
	pendingExports []string
	// scanner lexes interpolation holes the way the program itself was lexed.
	scanner *token.Scanner
	tokens  []token.Token
	pos     int
	depth   int
	// strict enables the script-conformance rules upstream Buzz enforces: no
	// control-flow statements at the program top level, and labeled call
	// arguments. On by default via Parse (upstream parity); ParseEmbedded clears
	// it for gopherbuzz's embedded use (REPL/eval/magusfiles), where top-level
	// statements are the whole point.
	strict bool
	// fromDepth counts the `from { ... }` block expressions currently open, which
	// is what makes `out` a statement keyword inside one and an ordinary
	// identifier everywhere else.
	fromDepth int
	// interpDepth counts the interpolation holes this parser sits inside.
	interpDepth int
	// typeTextSkips are half-open token spans that skipType consumed but that
	// readType must leave out of the annotation text it reconstructs (a function
	// type's `!>` error set and `*>` yield type). Append-only for the parse.
	typeTextSkips [][2]int
	// eraseTypeArgs makes skipType drop an instantiation's type arguments from the
	// reconstructed text; see readRuntimeType.
	eraseTypeArgs bool
	// importUsage tracks, for unused-import detection (BZZ3001), whether each
	// top-level import's namespace-binding name (alias or basename; see
	// registerImportBinding) was referenced anywhere in this parse. Populated by
	// parseImport, updated by markImportUsed. Tracking happens HERE, during
	// parsing, rather than by walking the finished *ast.Program: a namespaced
	// object-literal type (`ns\Type{...}`) lowers to ast.ObjectLit{TypeName:
	// "Type"} and discards the "ns" identifier outright (see the LBrace case in
	// parsePostfix), so by the time parsing finishes there is nothing left in the
	// tree to walk for that usage. nil until the first import statement, so a
	// program with no imports pays nothing.
	importUsage map[string]*importBinding
	// findings are the mistakes the parser can read past, in source order.
	findings []syntaxFinding
}

func newParser(sc *token.Scanner, tokens []token.Token) *parser {
	return &parser{scanner: sc, tokens: tokens}
}

// importBinding is one top-level import's namespace-binding name, tracked for unused-
// import detection. path/alias are carried for the diagnostic message (see
// unusedImportDiag); referenced flips true the moment markImportUsed sees the binding
// name consumed as an identifier reference (see parser.importUsage).
type importBinding struct {
	line, col   int
	path, alias string
	referenced  bool
}

// registerImportBinding records stmt's namespace-binding name, if it has one, for
// unused-import detection. A flat import (`as _`) or a selective import (`import a, b
// from "path"`) splats its members directly into scope with no single name to check -
// tracking each flattened symbol individually would be a broader "unused local"
// question, not "unused import", so those forms are left alone rather than risking a
// noisy check. The binding-name computation mirrors checker.go's collectTopLevel.
func (p *parser) registerImportBinding(stmt *ast.ImportStmt) {
	if stmt.Alias == "_" || len(stmt.Only) > 0 {
		return
	}
	name := stmt.Alias
	if name == "" {
		parts := strings.Split(strings.TrimPrefix(stmt.Path, "buzz:"), "/")
		name = parts[len(parts)-1]
	}
	if _, exists := p.importUsage[name]; exists {
		return // a re-import under the same binding name; keep its first position
	}
	if p.importUsage == nil {
		p.importUsage = map[string]*importBinding{}
	}
	p.importUsage[name] = &importBinding{line: stmt.Line, col: stmt.Col, path: stmt.Path, alias: stmt.Alias}
}

// markImportUsed records that name was referenced as an identifier: a value, the base
// of a `.`/`\` chain (parsePrimary), or the base of a type annotation (skipType). A
// miss (name is not a tracked import binding, or none are tracked at all) is a
// harmless no-op on a nil/empty map, so every identifier reference can call this
// unconditionally without a guard.
func (p *parser) markImportUsed(name string) {
	if b, ok := p.importUsage[name]; ok {
		b.referenced = true
	}
}

// markQualifiers marks the namespace of every `ns\T` among the tokens from from up
// to the current position. A type the parser consumes as raw tokens (`[<T>]`,
// `{<K: V>}`, `obj{...}`, `::<T>`) never reaches skipType's own mark, and upstream
// counts a type annotation as a use of its import (Parser.zig parseUserType).
func (p *parser) markQualifiers(from int) {
	for i := from; i+1 < p.pos && i+1 < len(p.tokens); i++ {
		if p.tokens[i].Kind == token.Ident && p.tokens[i+1].Kind == token.Backslash {
			p.markImportUsed(p.tokens[i].Val)
		}
	}
}

// Parse tokenizes src and returns a Program using upstream Buzz's rules: the
// program top level may contain only declarations, imports, and expression
// statements (no control flow), and call arguments after the first must be
// labeled. This is the default because it matches upstream — leniency is the
// deviation, not strictness, so it must be opted into explicitly (ParseEmbedded).
func Parse(src string) (*ast.Program, error) {
	return parseModed(nil, nil, src, true)
}

// ParseEmbedded relaxes the two script-conformance rules Parse enforces (top-level
// statements and labeled args) for gopherbuzz's embedded use: the REPL, magus
// eval, magusfile loading, and interactive snippets, where top-level statements
// are the whole point. It is the named, deliberate deviation from upstream Buzz.
func ParseEmbedded(src string) (*ast.Program, error) {
	return parseModed(nil, nil, src, false)
}

// Parser parses with a host's Scanner and ParseCache. The zero value is Parse and
// ParseEmbedded; a nil Cache caches nothing and a nil Scanner scans upstream Buzz.
type Parser struct {
	Scanner *token.Scanner
	Cache   *ParseCache
}

// Parse is the package-level Parse, lexing with p.Scanner through p.Cache. Each
// call returns a new Program the caller owns.
func (p Parser) Parse(src string) (*ast.Program, error) {
	return parseModed(p.Cache, p.Scanner, src, true)
}

// ParseEmbedded is the package-level ParseEmbedded, lexing with p.Scanner through
// p.Cache. Each call returns a new Program the caller owns.
func (p Parser) ParseEmbedded(src string) (*ast.Program, error) {
	return parseModed(p.Cache, p.Scanner, src, false)
}

// ParseCache memoizes the lexing step of parsing by source text. A host that runs
// many sessions over the same modules lexes each module once instead of several
// times per session: every import is lexed for its namespace, its declarations and
// its code. Sessions lex through it when given WithParseCache; a host's own parses
// go through its Parse and ParseEmbedded methods.
//
// A ParseCache is safe for concurrent use by any number of sessions. It retains each
// cached source string and its tokens; when an insert would pass the bound it drops
// every entry and starts over, so a long-lived host does not hold every revision of
// every file it has read. Sources shorter than 256 bytes, and sources that fail to
// lex, are never cached. The cached tokens are read only by the parser and never
// reach a caller, so no session can alter what another reads.
type ParseCache struct {
	maxBytes int

	mu     sync.RWMutex
	tokens map[parseKey][]token.Token
	bytes  int
}

// parseKey holds an entry per Scanner, so sessions that scan differently never
// read each other's tokens.
type parseKey struct {
	scanner *token.Scanner
	src     string
}

// NewParseCache returns an empty cache that retains about maxBytes at most, counting
// each entry's source text and its tokens. A maxBytes of zero or less retains
// nothing, the same as passing no cache.
func NewParseCache(maxBytes int) *ParseCache {
	return &ParseCache{maxBytes: maxBytes, tokens: map[parseKey][]token.Token{}}
}

// Parse is the package-level Parse, lexing through c. Each call returns a new Program
// the caller owns. A nil c caches nothing.
func (c *ParseCache) Parse(src string) (*ast.Program, error) {
	return parseModed(c, nil, src, true)
}

// ParseEmbedded is the package-level ParseEmbedded, lexing through c. Each call
// returns a new Program the caller owns. A nil c caches nothing.
func (c *ParseCache) ParseEmbedded(src string) (*ast.Program, error) {
	return parseModed(c, nil, src, false)
}

// minCachedSource keeps interpolation fragments and one-line snippets, which are cheap
// to lex and numerous, out of the cache.
const minCachedSource = 256

var tokenSize = int(reflect.TypeFor[token.Token]().Size())

// tokenize is sc.Tokenize through the cache; a nil c caches nothing.
func (c *ParseCache) tokenize(sc *token.Scanner, src string) ([]token.Token, error) {
	if c == nil || c.maxBytes <= 0 || len(src) < minCachedSource {
		return sc.Tokenize(src)
	}
	key := parseKey{scanner: sc, src: src}
	c.mu.RLock()
	toks, ok := c.tokens[key]
	c.mu.RUnlock()
	if ok {
		return toks, nil
	}
	toks, err := sc.Tokenize(src)
	if err != nil {
		return nil, err
	}
	// The key holds the whole source alive, so it counts toward the bound too.
	size := len(src) + len(toks)*tokenSize
	if size > c.maxBytes {
		return toks, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if cached, ok := c.tokens[key]; ok {
		return cached, nil
	}
	if c.bytes+size > c.maxBytes {
		clear(c.tokens)
		c.bytes = 0
	}
	c.tokens[key] = toks
	c.bytes += size
	return toks, nil
}

// parseModed parses src strict (Parse) or embedded (ParseEmbedded), lexing with sc
// through c.
func parseModed(c *ParseCache, sc *token.Scanner, src string, strict bool) (*ast.Program, error) {
	toks, err := c.tokenize(sc, src)
	if err != nil {
		return nil, err
	}
	p := newParser(sc, toks)
	p.strict = strict
	prog, err := p.parseProgram()
	if err = p.failure(err); err != nil {
		return nil, err
	}
	return prog, nil
}

// unusedImportDiag is one unreferenced top-level import found while parsing (see
// parser.importUsage); parseModedTracked's second return value. Path/Alias are the
// import statement's own literal path and (if present) alias, for a message that
// names exactly what the source says, not just the derived binding name.
type unusedImportDiag struct {
	Line, Col   int
	Path, Alias string
}

// parseModedTracked parses src like parseModed, additionally returning a warning for
// every top-level import whose namespace binding went unreferenced (BZZ3001). It does
// its own tokenize+parse rather than reusing Parse/ParseEmbedded, because those two are
// public API — changing their signature to expose parser.importUsage would ripple into
// every caller outside this package. Used only by Session.checkShared, which already
// treats parsing as the expensive, non-hot-path step (checkShared's own doc comment:
// resolving imports executes code and reads files from disk).
func parseModedTracked(c *ParseCache, sc *token.Scanner, src string, strict bool) (*ast.Program, []unusedImportDiag, []syntaxFinding, error) {
	toks, err := c.tokenize(sc, src)
	if err != nil {
		return nil, nil, nil, err
	}
	p := newParser(sc, toks)
	p.strict = strict
	prog, err := p.parseProgram()
	if err != nil {
		return nil, nil, nil, p.failure(err)
	}
	if len(p.importUsage) == 0 {
		return prog, nil, p.findings, nil
	}
	warnings := make([]unusedImportDiag, 0, len(p.importUsage))
	for _, b := range p.importUsage {
		if !b.referenced {
			warnings = append(warnings, unusedImportDiag{Line: b.line, Col: b.col, Path: b.path, Alias: b.alias})
		}
	}
	// Map iteration order is random; sort by position for deterministic output.
	sort.Slice(warnings, func(i, j int) bool {
		if warnings[i].Line != warnings[j].Line {
			return warnings[i].Line < warnings[j].Line
		}
		return warnings[i].Col < warnings[j].Col
	})
	return prog, warnings, p.findings, nil
}

func (p *parser) peek() token.Token {
	if p.pos >= len(p.tokens) {
		return token.Token{Kind: token.EOF}
	}
	return p.tokens[p.pos]
}

func (p *parser) peekAt(n int) token.Token {
	if p.pos+n >= len(p.tokens) {
		return token.Token{Kind: token.EOF}
	}
	return p.tokens[p.pos+n]
}

func (p *parser) advance() token.Token {
	t := p.peek()
	if t.Kind != token.EOF {
		p.pos++
	}
	return t
}

func (p *parser) check(k token.Kind) bool { return p.peek().Kind == k }

func (p *parser) eat(k token.Kind) (token.Token, error) {
	t := p.peek()
	if t.Kind != k {
		return token.Token{}, fmt.Errorf("buzz: line %d:%d: expected %s, got %s", t.Line, t.Col, k, t.Kind)
	}
	p.advance()
	return t, nil
}

func (p *parser) eatIdent() (token.Token, error) {
	t := p.peek()
	if t.Kind != token.Ident {
		return token.Token{}, fmt.Errorf("buzz: line %d:%d: expected identifier, got %s", t.Line, t.Col, t.Kind)
	}
	p.advance()
	return t, nil
}

// reservedIdents are words upstream Buzz reserves as keywords. gopherbuzz lexes
// them as identifiers, but for strict parity it must reject them as BINDING names —
// var/final/fun/param/object/field/enum/case/namespace/loop-var. They remain usable
// in non-binding positions (member access, map keys, type names) exactly as upstream
// allows. Each maps to the name its diagnostic offers.
//
// `test` is the one deliberate omission: it is a contextual soft keyword here (see
// parseStmt) because every magus target set defines `export fun test(...)`, the
// canonical test target. Reserving it would break the magus CLI's core target
// model, so test stays usable as a binding name — the single justified place
// gopherbuzz is intentionally a superset of upstream.
var reservedIdents = map[string]string{
	"out": "output", "from": "source", "match": "found", "pat": "pattern",
	"fib": "fiber", "rg": "range", "obj": "item", "ud": "userdata", "zdef": "ffi",
	"typeof": "typeName", "type": "kind", "protocol": "scheme", "static": "fixed",
	"extern": "external", "double": "amount", "any": "value", "Function": "Callback",
	"int": "number", "str": "text", "bool": "flag", "void": "nothing",
}

// IsReservedIdent reports whether name is a word upstream Buzz reserves, so it
// cannot be used as a plain binding name. A code GENERATOR emitting Buzz needs
// this: a Go field named Type mirrors to a field named `type`, which does not
// parse, and the generator has to reach for a free identifier (@"type") instead.
// Exported so there is one list rather than a copy that silently drifts from the
// parser's.
func IsReservedIdent(name string) bool { return reservedIdents[name] != "" }

// eatBindingIdent consumes an identifier used as a binding name and rejects any
// upstream-reserved word (strict parity with upstream Buzz).
func (p *parser) eatBindingIdent() (token.Token, error) {
	t := p.peek()
	if t.Kind.IsKeyword() {
		return t, reservedName(t, p.peekAt(1)).typeError
	}
	t, err := p.eatIdent()
	if err != nil {
		return t, err
	}
	// A free identifier (@"...") carries its spelling in quotes precisely so a
	// reserved word can be used as a name, so the rule does not apply to it.
	if t.At || reservedIdents[t.Val] == "" {
		return t, nil
	}
	found := reservedName(t, p.peek())
	if p.peek().Kind == token.Ident {
		return t, found.typeError
	}
	p.findings = append(p.findings, found)
	return t, nil
}

// optSemicolon consumes a trailing semicolon if present.
func (p *parser) optSemicolon() {
	if p.check(token.Semicolon) {
		p.advance()
	}
}

// endStmt ends a statement whose `;` is optional here, but refuses a string
// literal on the same line, as upstream's E74 does. Without that, `r"x"` reads
// as two statements where a host scanner reads one string.
func (p *parser) endStmt() error {
	if p.check(token.Semicolon) {
		p.advance()
		return nil
	}
	t := p.peek()
	if (t.Kind == token.String || t.Kind == token.InterpStr) && p.pos > 0 && p.tokens[p.pos-1].Line == t.Line {
		return fmt.Errorf("buzz: line %d:%d: expected ';' after statement, got %s", t.Line, t.Col, t.Kind)
	}
	return nil
}

func (p *parser) parseProgram() (*ast.Program, error) {
	prog := &ast.Program{}
	for !p.check(token.EOF) {
		s, err := p.parseStmt()
		if err != nil {
			return nil, err
		}
		if s != nil {
			if p.strict {
				p.checkTopLevelStmt(s)
			}
			prog.Stmts = append(prog.Stmts, s)
		}
	}
	if err := p.applyPendingExports(prog); err != nil {
		return nil, err
	}
	return prog, nil
}

// applyPendingExports marks each declaration named by a standalone `export name;`
// statement as exported. Deferred to here because the statement may precede or follow
// the declaration it names, and only now is the whole file known.
func (p *parser) applyPendingExports(prog *ast.Program) error {
	for _, name := range p.pendingExports {
		found := false
		for _, st := range prog.Stmts {
			switch d := st.(type) {
			case *ast.FunDecl:
				if d.Name == name {
					d.IsExported, found = true, true
				}
			case *ast.ObjectDecl:
				if d.Name == name {
					d.IsExported, found = true, true
				}
			case *ast.EnumDecl:
				if d.Name == name {
					d.IsExported, found = true, true
				}
			case *ast.DeclStmt:
				if d.Name == name {
					d.IsExported, found = true, true
				}
			}
		}
		if !found {
			return fmt.Errorf("export %s: no declaration named %s in this file", name, name)
		}
	}
	p.pendingExports = nil
	return nil
}

// checkTopLevelStmt enforces the strict-mode rule that a program's top level
// holds only declarations, imports, and expression statements — matching upstream
// Buzz, which requires control flow to live inside a function (run-script invokes
// main). Notes any control-flow / return / throw / bare-block statement at script
// scope.
func (p *parser) checkTopLevelStmt(s ast.Node) {
	var kind string
	switch n := s.(type) {
	case *ast.IfStmt:
		kind = "if"
	case *ast.WhileStmt:
		kind = "while"
	case *ast.ForStmt:
		kind = "for"
	case *ast.ForEachStmt:
		kind = "foreach"
	case *ast.DoStmt:
		kind = "do/until"
	case *ast.TryStmt:
		kind = "try"
	case *ast.ThrowStmt:
		kind = "throw"
	case *ast.ReturnStmt:
		kind = "return"
	case *ast.BreakStmt:
		kind = "break"
	case *ast.ContinueStmt:
		kind = "continue"
	case *ast.BlockStmt:
		kind = "block"
	default:
		_ = n
		return
	}
	pos := ast.NodePos(s)
	p.findings = append(p.findings, syntaxFinding{typeError: typeError{
		Line: pos.Line, Col: pos.Col, Code: TopLevelStatement,
		Msg: fmt.Sprintf("%s statement is not allowed at the top level: move it into `fun main() > void { ... }`, which runs by itself", kind),
	}})
}

func (p *parser) parseStmt() (ast.Node, error) {
	t := p.peek()
	// `test` is a *contextual* soft keyword, not a reserved word: it introduces a
	// test block only in the unambiguous statement-leading shape `test "name" {`.
	// Everywhere else `test` stays an ordinary identifier — so a magusfile target
	// `export fun test(...)`, a variable named `test`, or a call `test(...)` all
	// still parse. This deliberately accepts a superset of upstream Buzz (which
	// hard-reserves `test`): every upstream `test "..." {}` runs identically, and
	// the embedding keeps `test` usable as an identifier. (No other juxtaposition
	// of an identifier and a string literal is valid Buzz, so the lookahead is
	// unambiguous.)
	if t.Kind == token.Ident && t.Val == "test" &&
		p.peekAt(1).Kind == token.String && p.peekAt(2).Kind == token.LBrace {
		return p.parseTestDecl()
	}
	// `protocol` is contextual for the same reason `test` is: upstream hard-reserves
	// it, but reserving it here would break any embedding that already uses the word
	// as a name. The statement-leading `protocol Name {` shape is unambiguous -- two
	// juxtaposed identifiers followed by a brace is not otherwise valid Buzz.
	if t.Kind == token.Ident && t.Val == "protocol" && !t.At &&
		p.peekAt(1).Kind == token.Ident && p.peekAt(2).Kind == token.LBrace {
		return p.parseProtocolDecl()
	}
	// `_: T = expr` is an ANNOTATED discard: upstream uses it to assert that a value
	// matches a type without binding it (anonymous-objects.buzz checks a structural
	// `obj{ ... }` type this way). Parsing it as an ordinary declaration named `_` makes
	// the checker perform exactly that compatibility check; nothing reads the binding.
	if t.Kind == token.Ident && t.Val == "_" && !t.At && p.peekAt(1).Kind == token.Colon {
		p.advance() // `_`
		p.advance() // ':'
		annot, err := p.readType()
		if err != nil {
			return nil, err
		}
		if _, err := p.eat(token.Assign); err != nil {
			return nil, err
		}
		val, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if err := p.endStmt(); err != nil {
			return nil, err
		}
		return &ast.DeclStmt{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Name: "_", TypeAnnot: annot, Value: val}, nil
	}
	// A statement-position `match (`: the same node the expression form produces,
	// wrapped so its value is discarded. Contextual for the same reason as above.
	if t.Kind == token.Ident && t.Val == "match" && !t.At && p.peekAt(1).Kind == token.LParen {
		m, err := p.parseMatch()
		if err != nil {
			return nil, err
		}
		p.optSemicolon()
		return &ast.ExprStmt{Pos: ast.NodePos(m), Expr: m}, nil
	}
	// `extern fun name(...) > T;` declares a native function's SIGNATURE with no
	// body: how upstream types its stdlib (src/lib/*.buzz). Contextual like
	// `test`: `extern` is a reserved word, so it can never be a binding name, but
	// it stays an ordinary identifier in every position other than this one.
	if t.Kind == token.Ident && t.Val == "extern" && p.peekAt(1).Kind == token.Fun {
		return p.parseExternFunDecl()
	}
	// `out expr;` leaves the enclosing block expression. Contextual like `test`:
	// outside a `from` block `out` stays an ordinary identifier, so the check is
	// gated on one actually being open.
	if t.Kind == token.Ident && t.Val == "out" && p.fromDepth > 0 {
		p.advance()
		val, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		p.optSemicolon()
		return &ast.OutStmt{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Value: val}, nil
	}
	switch t.Kind {
	case token.Namespace:
		return p.parseNamespace()
	case token.Import:
		return p.parseImport()
	case token.Export:
		// A doc comment above `export fun f()` lands on the `export` token; carry it
		// onto the declaration so an exported handler is documented like a bare one.
		exportDoc := t.Doc
		if err := p.enter("export"); err != nil {
			return nil, err
		}
		defer p.leave()
		p.advance()
		node, err := p.parseStmt()
		if err != nil {
			return nil, err
		}
		switch n := node.(type) {
		case *ast.FunDecl:
			n.IsExported = true
			if n.Doc == "" {
				n.Doc = exportDoc
			}
		case *ast.DeclStmt:
			n.IsExported = true
		case *ast.ObjectDecl:
			n.IsExported = true
		case *ast.EnumDecl:
			n.IsExported = true
		default:
			// `export name;`, upstream's standalone form, where the declaration is
			// written plainly and exported by a later statement (see its
			// tests/utils/testing.buzz). It parses as an expression statement, so the
			// cases above do not match it, and it used to fall through here and be
			// DISCARDED: the export vanished with no diagnostic, and the name stayed
			// invisible to importers.
			//
			// Recorded by name and resolved once the whole program is parsed, because
			// the declaration may come either before or after this statement.
			es, ok := node.(*ast.ExprStmt)
			if !ok {
				return nil, fmt.Errorf("buzz: line %d:%d: export must name a declaration", t.Line, t.Col)
			}
			// `export X as Y;` re-exports a value under a new name. `as` is Buzz's cast
			// operator, so it parses as an AsExpr whose "type" is really the alias,
			// and the meaning is exactly `export final Y = X`, so it DESUGARS into
			// one. That reuses the declaration export path whole; a re-export needs no
			// runtime machinery of its own.
			if as, ok := es.Expr.(*ast.AsExpr); ok && !as.Optional {
				return &ast.DeclStmt{
					Pos:        ast.Pos{Line: t.Line, Col: t.Col},
					IsExported: true,
					IsConst:    true,
					Name:       as.TypeName,
					Value:      as.Expr,
				}, nil
			}
			id, ok := es.Expr.(*ast.IdentExpr)
			if !ok {
				return nil, fmt.Errorf("buzz: line %d:%d: export must name a declaration or re-export a value with `as`", t.Line, t.Col)
			}
			p.pendingExports = append(p.pendingExports, id.Name)
			return nil, nil
		}
		return node, nil
	case token.Final, token.Var:
		return p.parseDecl()
	case token.Return:
		return p.parseReturn()
	case token.If:
		return p.parseIf()
	case token.While:
		return p.parseWhile()
	case token.Do:
		return p.parseDoUntil()
	case token.For:
		return p.parseForLoop()
	case token.Foreach:
		return p.parseForeach()
	case token.Try:
		return p.parseTryCatch()
	case token.Throw:
		return p.parseThrow()
	case token.Yield, token.Resume, token.Resolve:
		// yield/resume/resolve are expression-level keywords; parse as ExprStmt.
		expr, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.eat(token.Semicolon); err != nil {
			return nil, err
		}
		return &ast.ExprStmt{Pos: ast.NodePos(expr), Expr: expr}, nil
	case token.Break:
		p.advance()
		label := p.parseLoopTargetLabel()
		p.optSemicolon()
		return &ast.BreakStmt{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Label: label}, nil
	case token.Continue:
		p.advance()
		label := p.parseLoopTargetLabel()
		p.optSemicolon()
		return &ast.ContinueStmt{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Label: label}, nil
	case token.Object:
		return p.parseObjectDecl()
	case token.Enum:
		return p.parseEnumDecl()
	case token.Fun:
		if next := p.peekAt(1).Kind; next == token.Ident || next.IsKeyword() {
			return p.parseFunDecl()
		}
		return p.parseExprOrAssign()
	case token.LBrace:
		return p.parseBlock()
	case token.Semicolon:
		p.advance()
		//nolint:nilnil // empty statement (lone ';'); both callers skip nil nodes
		return nil, nil
	default:
		return p.parseExprOrAssign()
	}
}

func (p *parser) parseImport() (*ast.ImportStmt, error) {
	t, _ := p.eat(token.Import)
	// The selective form `import a, b from "path"` names its members BEFORE the path,
	// so an identifier here (rather than a string) is what distinguishes it.
	var only []string
	if p.check(token.Ident) {
		for {
			id, err := p.eatBindingIdent()
			if err != nil {
				return nil, err
			}
			only = append(only, id.Val)
			if !p.check(token.Comma) {
				break
			}
			p.advance()
		}
		if !p.check(token.Ident) || p.peek().Val != "from" {
			return nil, fmt.Errorf("buzz: line %d:%d: expected `from` after the imported names", p.peek().Line, p.peek().Col)
		}
		p.advance() // `from`
	}
	pathTok, err := p.eat(token.String)
	if err != nil {
		return nil, err
	}
	var alias string
	if p.check(token.As) {
		p.advance()
		// Accept any identifier including "_" (flat/erase import)
		if p.check(token.Ident) {
			alias = p.advance().Val
			for p.check(token.Backslash) {
				p.advance()
				seg, err := p.eat(token.Ident)
				if err != nil {
					return nil, err
				}
				alias += `\` + seg.Val
			}
		}
	}
	p.optSemicolon()
	stmt := &ast.ImportStmt{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Path: pathTok.Val, Alias: alias, Only: only}
	p.registerImportBinding(stmt)
	return stmt, nil
}

func (p *parser) parseNamespace() (*ast.NamespaceStmt, error) {
	t, _ := p.eat(token.Namespace)
	nameTok, err := p.eatBindingIdent()
	if err != nil {
		return nil, err
	}
	// Consume optional backslash-separated path segments (e.g. namespace a\b\c)
	// by treating '\' as punctuation and consuming ident pairs until none remain.
	// We just build a human-readable name string; no semantic enforcement yet.
	name := nameTok.Val
	for p.check(token.Backslash) {
		p.advance()
		if !p.check(token.Ident) {
			break
		}
		name += `\` + p.advance().Val
	}
	p.optSemicolon()
	return &ast.NamespaceStmt{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Name: name}, nil
}

func (p *parser) parseDecl() (*ast.DeclStmt, error) {
	t := p.advance() // const/final/var
	isConst := t.Kind == token.Final
	nameTok, err := p.eatBindingIdent()
	if err != nil {
		return nil, err
	}
	var typeAnnot string
	if p.check(token.Colon) {
		p.advance()
		if typeAnnot, err = p.readType(); err != nil {
			return nil, err
		}
	}
	pos := ast.Pos{Line: t.Line, Col: t.Col}
	// A nullable declaration may omit its initializer: `final hello: int?;` binds
	// null. Only nullable types get this; anything else still has to be assigned.
	if strings.HasSuffix(typeAnnot, "?") && !p.check(token.Assign) {
		if err := p.endStmt(); err != nil {
			return nil, err
		}
		return &ast.DeclStmt{Pos: pos, IsConst: isConst, Name: nameTok.Val, TypeAnnot: typeAnnot, Value: &ast.NullLit{Pos: pos}}, nil
	}
	if _, err := p.eat(token.Assign); err != nil {
		return nil, err
	}
	val, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if err := p.endStmt(); err != nil {
		return nil, err
	}
	return &ast.DeclStmt{Pos: pos, IsConst: isConst, Name: nameTok.Val, TypeAnnot: typeAnnot, Value: val}, nil
}

// skipType skips a type expression; types are unused at runtime in Phase 1/3.
func (p *parser) skipType() error {
	// `mut` is a leading modifier on a collection/object type (mut [int], mut Foo).
	// Mutability is enforced on the value at runtime, so the annotation is consumed
	// and otherwise ignored here.
	if p.check(token.Mut) {
		p.advance()
	}
	t := p.peek()
	switch t.Kind {
	case token.Ident, token.Void:
		// `obj{ field: T }` is an anonymous (structural) object type. Types are erased
		// here, so the shape only has to be consumed.
		if t.Kind == token.Ident && t.Val == "obj" && p.peekAt(1).Kind == token.LBrace {
			p.advance()
			return p.skipBalancedBraces()
		}
		p.advance()
		// A type annotation never routes through parsePrimary (skipType consumes
		// tokens directly, building no IdentExpr), so a namespaced type
		// (serialize\Boxed) needs its own unused-import mark here.
		p.markImportUsed(t.Val)
		// Namespace-qualified type: serialize\Boxed, foo\bar\Baz.
		for p.check(token.Backslash) {
			p.advance()
			if _, err := p.eat(token.Ident); err != nil {
				return err
			}
		}
		// A generic instantiation: `Payload::<str, int>` (or the bare `Foo<T>`
		// spelling). An annotation keeps the arguments for the checker to
		// substitute; a runtime type test drops them (see readRuntimeType).
		if p.check(token.Colon) && p.peekAt(1).Kind == token.Colon && p.peekAt(2).Kind == token.Lt {
			from := p.pos
			if _, err := p.skipTypeParams(); err != nil {
				return err
			}
			p.skipTypeArgsText(from)
		} else if p.check(token.Lt) {
			from := p.pos
			if err := p.skipGenericArgs(); err != nil {
				return err
			}
			p.skipTypeArgsText(from)
		}
		if p.check(token.Question) {
			p.advance()
		}
	case token.LBracket:
		if err := p.enter("list type"); err != nil {
			return err
		}
		defer p.leave()
		p.advance()
		if err := p.skipType(); err != nil {
			return err
		}
		if _, err := p.eat(token.RBracket); err != nil {
			return err
		}
		if p.check(token.Question) {
			p.advance()
		}
	case token.LBrace:
		if err := p.enter("map type"); err != nil {
			return err
		}
		defer p.leave()
		p.advance()
		if err := p.skipType(); err != nil {
			return err
		}
		if _, err := p.eat(token.Colon); err != nil {
			return err
		}
		if err := p.skipType(); err != nil {
			return err
		}
		if _, err := p.eat(token.RBrace); err != nil {
			return err
		}
		if p.check(token.Question) {
			p.advance()
		}
	case token.Fun:
		if err := p.enter("function type"); err != nil {
			return err
		}
		defer p.leave()
		p.advance()
		// A function TYPE may itself be generic: `fun::<C, D>() > int`. Erased like
		// every other type parameter, so it only has to parse.
		if _, err := p.typeParamList(); err != nil {
			return err
		}
		if _, err := p.eat(token.LParen); err != nil {
			return err
		}
		for !p.check(token.RParen) && !p.check(token.EOF) {
			// A function-type parameter may be named (`code: str`, the upstream
			// spelling) or a bare type (`str`). Consume the optional `name:`
			// prefix, then the parameter's type.
			if p.check(token.Ident) && p.peekAt(1).Kind == token.Colon {
				p.advance() // name
				p.advance() // ':'
			}
			if err := p.skipType(); err != nil {
				return err
			}
			if !p.check(token.Comma) {
				break
			}
			p.advance()
		}
		if _, err := p.eat(token.RParen); err != nil {
			return err
		}
		// The return type follows an explicit `>` arrow (`fun (...) > void`); the
		// arrowless form leaves it implicit. skipType handles void and a trailing
		// `?`. A `?` after the whole type makes the function value itself optional.
		if p.check(token.Gt) {
			p.advance()
			if err := p.skipType(); err != nil {
				return err
			}
		} else if p.isTypeStart() {
			if err := p.skipType(); err != nil {
				return err
			}
		}
		// A function TYPE carries the same error-set and yield-type suffixes a
		// declaration does: `fn: fun (v: int) > int !> str` and
		// `fn: fun () > int *> int?` both appear in parameter position upstream.
		// Neither is part of the type's identity (a thrown error set and a yield
		// type never affect assignability), so the span is recorded for readType
		// to drop rather than folded into the annotation text.
		for p.check(token.ErrArrow) || p.check(token.YieldArrow) {
			from := p.pos
			p.advance()
			if err := p.skipType(); err != nil {
				return err
			}
			p.typeTextSkips = append(p.typeTextSkips, [2]int{from, p.pos})
		}
		if p.check(token.Question) {
			p.advance()
		}
	default:
		return fmt.Errorf("buzz: line %d:%d: expected type, got token %d", t.Line, t.Col, t.Kind)
	}
	return nil
}

// readType reads a type expression and returns its compact text representation.
// This captures the same tokens as skipType but reconstructs a string for the type checker.
func (p *parser) readType() (string, error) {
	before := p.pos
	if err := p.skipType(); err != nil {
		return "", err
	}
	return p.joinTokens(before, p.pos), nil
}

// readRuntimeType reads a type the VM compares against a value's runtime type
// (`is`, `as`, a catch clause, a `<T>` type value). The VM erases type
// arguments, so they are dropped here and `x is Payload::<str, int>` tests
// against `Payload`.
func (p *parser) readRuntimeType() (string, error) {
	outer := p.eraseTypeArgs
	p.eraseTypeArgs = true
	defer func() { p.eraseTypeArgs = outer }()
	return p.readType()
}

// skipTypeArgsText drops the type-argument span from `from` to the current
// position out of the reconstructed text while reading a runtime type.
func (p *parser) skipTypeArgsText(from int) {
	if p.eraseTypeArgs {
		p.typeTextSkips = append(p.typeTextSkips, [2]int{from, p.pos})
	}
}

// joinTokens concatenates the text of tokens[from:to].
func (p *parser) joinTokens(from, to int) string {
	var sb strings.Builder
	for i := from; i < to; i++ {
		if p.inTypeTextSkip(i) {
			continue
		}
		sb.WriteString(tokenText(p.tokens[i]))
	}
	return sb.String()
}

// inTypeTextSkip reports whether token i falls in a span skipType consumed but
// deliberately kept out of the reconstructed annotation text.
func (p *parser) inTypeTextSkip(i int) bool {
	for _, span := range p.typeTextSkips {
		if i >= span[0] && i < span[1] {
			return true
		}
	}
	return false
}

// tokenText returns the source text for a single token.
func tokenText(t token.Token) string {
	switch t.Kind {
	case token.Ident:
		return t.Val
	case token.Void:
		return "void"
	case token.Fun:
		return "fun"
	case token.Mut:
		// The trailing space is the modifier's canonical spelling (types.mutPrefix
		// renders the same one), and it is also what separates it from a following
		// name: joinTokens concatenates without separators, so `mut Foo` would
		// otherwise come back as `mutFoo`. Dropping the token entirely is what used
		// to make `<mut [int]>` indistinguishable from `<[int]>`.
		return "mut "
	case token.LParen:
		return "("
	case token.RParen:
		return ")"
	case token.LBracket:
		return "["
	case token.RBracket:
		return "]"
	case token.LBrace:
		return "{"
	case token.RBrace:
		return "}"
	case token.Colon:
		return ":"
	case token.Comma:
		return ","
	case token.Lt:
		return "<"
	case token.Gt:
		return ">"
	case token.Question:
		return "?"
	case token.Backslash:
		return "\\"
	default:
		return ""
	}
}

// skipGenericArgs skips a balanced <...> generic argument list.
// skipTypeParams consumes an upstream `::<T, U>` clause and reports whether one was
// present. Type parameters are ERASED: nothing in the language reflects on them at
// runtime, so a generic function compiles to exactly the code its non-generic twin
// would, and a call site's type arguments only have to parse.
//
// `::` is two Colon tokens (there is no distinct token for it) and the argument
// list reuses skipGenericArgs, so nested `::<A::<B>>` fails for the same reason it
// does upstream: the trailing `>>` lexes as a shift.
func (p *parser) skipTypeParams() (bool, error) {
	if !(p.check(token.Colon) && p.peekAt(1).Kind == token.Colon && p.peekAt(2).Kind == token.Lt) {
		return false, nil
	}
	p.advance()
	p.advance()
	if err := p.skipGenericArgs(); err != nil {
		return false, err
	}
	return true, nil
}

// typeParamList consumes a DECLARATION's `::<T, U>` clause and returns its names.
// A use site (`f::<int>()`) goes through skipTypeParams.
func (p *parser) typeParamList() ([]string, error) {
	if !(p.check(token.Colon) && p.peekAt(1).Kind == token.Colon && p.peekAt(2).Kind == token.Lt) {
		return nil, nil
	}
	p.pos += 3
	var names []string
	for {
		name, err := p.eatIdent()
		if err != nil {
			return nil, err
		}
		names = append(names, name.Val)
		if p.check(token.Gt) {
			break
		}
		if _, err := p.eat(token.Comma); err != nil {
			return nil, err
		}
		if p.check(token.Gt) {
			break
		}
	}
	p.advance()
	return names, nil
}

// skipBalancedBraces consumes a { ... } group, nesting included.
func (p *parser) skipBalancedBraces() error {
	if _, err := p.eat(token.LBrace); err != nil {
		return err
	}
	defer p.markQualifiers(p.pos)
	for depth := 1; depth > 0; {
		switch p.peek().Kind {
		case token.LBrace:
			depth++
		case token.RBrace:
			depth--
		case token.EOF:
			t := p.peek()
			return fmt.Errorf("buzz: line %d:%d: unterminated anonymous object type", t.Line, t.Col)
		}
		p.advance()
	}
	return nil
}

func (p *parser) skipGenericArgs() error {
	if _, err := p.eat(token.Lt); err != nil {
		return err
	}
	defer p.markQualifiers(p.pos)
	depth, open := 1, 1
	for depth > 0 {
		if err := p.nestTypeArgs(&open); err != nil {
			return err
		}
		switch p.peek().Kind {
		case token.Lt:
			depth++
			p.advance()
		case token.Gt:
			depth--
			p.advance()
		case token.EOF:
			t := p.peek()
			return fmt.Errorf("buzz: line %d:%d: unterminated generic argument list", t.Line, t.Col)
		default:
			p.advance()
		}
	}
	return nil
}

// nestTypeArgs counts in open the brackets of every kind open in a generic
// argument list, which is consumed token by token rather than by skipType. The
// annotation parser recurses once per bracket, so the count shares the cap.
func (p *parser) nestTypeArgs(open *int) error {
	switch k := p.peek().Kind; {
	case k == token.Lt, k == token.LBracket, k == token.LBrace, k == token.LParen:
		*open++
		if p.depth+*open > maxParseDepth {
			return p.tooDeep("type argument")
		}
	case k == token.Gt, k == token.RBracket, k == token.RBrace, k == token.RParen:
		*open--
	}
	return nil
}

// readGenericArg consumes a balanced <...> generic argument list and returns
// the inner type text (e.g. "str" from "<str>"). Mirrors skipGenericArgs but
// preserves the source so the checker can resolve the element type.
func (p *parser) readGenericArg() (string, error) {
	if _, err := p.eat(token.Lt); err != nil {
		return "", err
	}
	before := p.pos
	defer p.markQualifiers(before)
	depth, open := 1, 1
	for depth > 0 {
		if err := p.nestTypeArgs(&open); err != nil {
			return "", err
		}
		switch p.peek().Kind {
		case token.Lt:
			depth++
			p.advance()
		case token.Gt:
			depth--
			if depth == 0 {
				inner := p.joinTokens(before, p.pos)
				p.advance()
				return inner, nil
			}
			p.advance()
		case token.EOF:
			t := p.peek()
			return "", fmt.Errorf("buzz: line %d:%d: unterminated generic argument list", t.Line, t.Col)
		default:
			p.advance()
		}
	}
	return "", nil
}

// isTypeStart reports whether the current token can begin a type.
func (p *parser) isTypeStart() bool {
	switch p.peek().Kind {
	case token.Ident, token.Void, token.LBracket, token.Fun:
		return true
	default:
		return false
	}
}

func (p *parser) parseReturn() (*ast.ReturnStmt, error) {
	t, _ := p.eat(token.Return)
	if p.check(token.Semicolon) {
		p.advance()
		return &ast.ReturnStmt{Pos: ast.Pos{Line: t.Line, Col: t.Col}}, nil
	}
	val, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if err := p.endStmt(); err != nil {
		return nil, err
	}
	return &ast.ReturnStmt{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Value: val}, nil
}

func (p *parser) parseIf() (*ast.IfStmt, error) {
	if err := p.enter("if statement"); err != nil {
		return nil, err
	}
	defer p.leave()
	t, _ := p.eat(token.If)
	cond, bindName, err := p.parseIfCond()
	if err != nil {
		return nil, err
	}
	then, err := p.parseBlock()
	if err != nil {
		return nil, err
	}
	out := &ast.IfStmt{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Cond: cond, Then: then, BindName: bindName}
	if p.check(token.Else) {
		p.advance()
		if p.check(token.If) {
			elseIf, err := p.parseIf()
			if err != nil {
				return nil, err
			}
			out.Else = elseIf
		} else {
			elseBlock, err := p.parseBlock()
			if err != nil {
				return nil, err
			}
			out.Else = elseBlock
		}
	}
	return out, nil
}

func (p *parser) parseTryCatch() (*ast.TryStmt, error) {
	t, _ := p.eat(token.Try)
	body, err := p.parseBlock()
	if err != nil {
		return nil, err
	}
	out := &ast.TryStmt{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Body: body}
	// Upstream allows several catch clauses, each narrowing on the error's type,
	// with an untyped one acting as the catch-all. At least one is required.
	for p.check(token.Catch) {
		ct := p.advance()
		clause := ast.CatchClause{Pos: ast.Pos{Line: ct.Line, Col: ct.Col}}
		// Catch-all form `catch { ... }` (upstream Buzz): no binding. The error is
		// still pushed by the VM, so bind it to a throwaway "_" slot the body ignores.
		clause.ErrName = "_"
		if p.check(token.LParen) {
			p.advance()
			nameTok, err := p.eatBindingIdent()
			if err != nil {
				return nil, err
			}
			clause.ErrName = nameTok.Val
			if p.check(token.Colon) {
				p.advance()
				if clause.TypeName, err = p.readRuntimeType(); err != nil {
					return nil, err
				}
			}
			if _, err := p.eat(token.RParen); err != nil {
				return nil, err
			}
		}
		catch, err := p.parseBlock()
		if err != nil {
			return nil, err
		}
		clause.Body = catch
		out.Catches = append(out.Catches, clause)
	}
	if len(out.Catches) == 0 {
		return nil, fmt.Errorf("buzz: line %d:%d: try requires at least one catch clause", t.Line, t.Col)
	}
	return out, nil
}

func (p *parser) parseThrow() (*ast.ThrowStmt, error) {
	t, _ := p.eat(token.Throw)
	val, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if err := p.endStmt(); err != nil {
		return nil, err
	}
	return &ast.ThrowStmt{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Value: val}, nil
}

func (p *parser) parseDoUntil() (*ast.DoStmt, error) {
	t, _ := p.eat(token.Do)
	body, err := p.parseBlock()
	if err != nil {
		return nil, err
	}
	if _, err := p.eat(token.Until); err != nil {
		return nil, err
	}
	hasParen := p.check(token.LParen)
	if hasParen {
		p.advance()
	}
	cond, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if hasParen {
		if _, err := p.eat(token.RParen); err != nil {
			return nil, err
		}
	}
	p.optSemicolon()
	return &ast.DoStmt{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Body: body, Cond: cond}, nil
}

func (p *parser) parseWhile() (*ast.WhileStmt, error) {
	t, _ := p.eat(token.While)
	cond, err := p.parseParenCond()
	if err != nil {
		return nil, err
	}
	label, err := p.parseLoopLabel()
	if err != nil {
		return nil, err
	}
	body, err := p.parseBlock()
	if err != nil {
		return nil, err
	}
	return &ast.WhileStmt{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Cond: cond, Body: body, Label: label}, nil
}

func (p *parser) parseForLoop() (*ast.ForStmt, error) {
	t, _ := p.eat(token.For)
	if _, err := p.eat(token.LParen); err != nil {
		return nil, err
	}
	out := &ast.ForStmt{Pos: ast.Pos{Line: t.Line, Col: t.Col}}
	for !p.check(token.Semicolon) {
		init, err := p.parseForInit()
		if err != nil {
			return nil, err
		}
		out.Init = append(out.Init, init)
		if !p.check(token.Comma) {
			break
		}
		p.advance()
	}
	if _, err := p.eat(token.Semicolon); err != nil {
		return nil, err
	}
	if !p.check(token.Semicolon) {
		cond, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		out.Cond = cond
	}
	if _, err := p.eat(token.Semicolon); err != nil {
		return nil, err
	}
	for !p.check(token.RParen) {
		post, err := p.parseAssignTail()
		if err != nil {
			return nil, err
		}
		out.Post = append(out.Post, post)
		if !p.check(token.Comma) {
			break
		}
		p.advance()
	}
	if _, err := p.eat(token.RParen); err != nil {
		return nil, err
	}
	label, err := p.parseLoopLabel()
	if err != nil {
		return nil, err
	}
	out.Label = label
	body, err := p.parseBlock()
	if err != nil {
		return nil, err
	}
	out.Body = body
	return out, nil
}

// parseForInit parses the for-loop init clause: a declaration or assignment/expr.
func (p *parser) parseForInit() (ast.Node, error) {
	if p.check(token.Final) || p.check(token.Var) {
		return p.parseDeclNoSemi()
	}
	// `for (i: int = 0; ...)`: upstream declares the loop variable with a type and
	// no final/var keyword. The `ident :` shape is unambiguous here: an assignment
	// tail can never carry a type annotation, so nothing else in for-init position
	// starts this way. It binds mutable, since a for-loop's own post clause assigns
	// to it.
	if p.check(token.Ident) && p.peekAt(1).Kind == token.Colon {
		return p.parseTypedForDecl()
	}
	return p.parseAssignTail()
}

// parseTypedForDecl parses a keyword-less typed declaration (`i: int = 0`) for a
// for-loop initializer. Separate from parseDecl only because that one opens by
// consuming the final/var token this form does not have.
func (p *parser) parseTypedForDecl() (*ast.DeclStmt, error) {
	nameTok, err := p.eatBindingIdent()
	if err != nil {
		return nil, err
	}
	if _, err := p.eat(token.Colon); err != nil {
		return nil, err
	}
	typeAnnot, err := p.readType()
	if err != nil {
		return nil, err
	}
	if _, err := p.eat(token.Assign); err != nil {
		return nil, err
	}
	val, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	return &ast.DeclStmt{
		Pos:       ast.Pos{Line: nameTok.Line, Col: nameTok.Col},
		Name:      nameTok.Val,
		TypeAnnot: typeAnnot,
		Value:     val,
	}, nil
}

// parseDeclNoSemi parses a const/var declaration without consuming a semicolon.
func (p *parser) parseDeclNoSemi() (*ast.DeclStmt, error) {
	t := p.advance()
	isConst := t.Kind == token.Final
	nameTok, err := p.eatBindingIdent()
	if err != nil {
		return nil, err
	}
	var typeAnnot string
	if p.check(token.Colon) {
		p.advance()
		if typeAnnot, err = p.readType(); err != nil {
			return nil, err
		}
	}
	if _, err := p.eat(token.Assign); err != nil {
		return nil, err
	}
	val, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	return &ast.DeclStmt{Pos: ast.Pos{Line: t.Line, Col: t.Col}, IsConst: isConst, Name: nameTok.Val, TypeAnnot: typeAnnot, Value: val}, nil
}

// parseAssignTail parses an expression and, if followed by '=', an assignment —
// without consuming a trailing semicolon.
func (p *parser) parseAssignTail() (ast.Node, error) {
	t := p.peek()
	expr, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if p.check(token.Assign) {
		p.advance()
		val, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if !isAssignable(expr) {
			return nil, fmt.Errorf("buzz: line %d:%d: invalid assignment target", t.Line, t.Col)
		}
		return &ast.AssignStmt{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Target: expr, Value: val}, nil
	}
	if op, ok := compoundAssignOp(p.peek().Kind); ok {
		p.advance()
		val, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if !isAssignable(expr) {
			return nil, fmt.Errorf("buzz: line %d:%d: invalid assignment target", t.Line, t.Col)
		}
		// Desugar `x op= v` into `x = x op v`, sharing the target node so the
		// checker and compiler see the ordinary assignment they already handle.
		// The target is therefore evaluated twice, so a receiver with side effects
		// (`f().n += 1`) would call f() twice where upstream calls it once; every
		// assignable target is an identifier, field, or subscript, and only a call
		// in that position makes the difference observable.
		pos := ast.Pos{Line: t.Line, Col: t.Col}
		return &ast.AssignStmt{
			Pos:    pos,
			Target: expr,
			Value:  &ast.BinaryExpr{Pos: pos, Op: op, Left: expr, Right: val},
		}, nil
	}
	return &ast.ExprStmt{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Expr: expr}, nil
}

// compoundAssignOp maps a compound-assignment token to the binary operator it
// applies, or reports false when k is not one.
func compoundAssignOp(k token.Kind) (string, bool) {
	switch k {
	case token.PlusAssign:
		return "+", true
	case token.MinusAssign:
		return "-", true
	case token.StarAssign:
		return "*", true
	case token.SlashAssign:
		return "/", true
	case token.PercentAssign:
		return "%", true
	case token.AmpAssign:
		return "&", true
	case token.PipeAssign:
		return "|", true
	case token.CaretAssign:
		return "^", true
	case token.ShlAssign:
		return "<<", true
	case token.ShrAssign:
		return ">>", true
	}
	return "", false
}

func (p *parser) parseForeach() (*ast.ForEachStmt, error) {
	t, _ := p.eat(token.Foreach)
	if _, err := p.eat(token.LParen); err != nil {
		return nil, err
	}
	first, err := p.eatBindingIdent()
	if err != nil {
		return nil, err
	}
	if p.check(token.Colon) {
		p.advance()
		if err := p.skipType(); err != nil {
			return nil, err
		}
	}
	out := &ast.ForEachStmt{Pos: ast.Pos{Line: t.Line, Col: t.Col}, ValName: first.Val}
	if p.check(token.Comma) {
		p.advance()
		second, err := p.eatBindingIdent()
		if err != nil {
			return nil, err
		}
		if p.check(token.Colon) {
			p.advance()
			if err := p.skipType(); err != nil {
				return nil, err
			}
		}
		out.KeyName = first.Val
		out.ValName = second.Val
	}
	if _, err := p.eat(token.In); err != nil {
		return nil, err
	}
	iter, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	out.Iter = iter
	if _, err := p.eat(token.RParen); err != nil {
		return nil, err
	}
	label, err := p.parseLoopLabel()
	if err != nil {
		return nil, err
	}
	out.Label = label
	body, err := p.parseBlock()
	if err != nil {
		return nil, err
	}
	out.Body = body
	return out, nil
}

// parseIfExpr parses the inline-if `if (cond) a else b`. Unlike the statement
// form the else branch is mandatory: an expression has to produce a value on
// every path. `else if` chains by recursing into the same production.
func (p *parser) parseIfExpr() (*ast.IfExpr, error) {
	if err := p.enter("if expression"); err != nil {
		return nil, err
	}
	defer p.leave()
	t, _ := p.eat(token.If)
	cond, bindName, err := p.parseIfCond()
	if err != nil {
		return nil, err
	}
	then, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.eat(token.Else); err != nil {
		return nil, err
	}
	els, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	return &ast.IfExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Cond: cond, Then: then, Else: els, BindName: bindName}, nil
}

// parseBlockExpr parses `from { stmts }`, a block used as an expression whose
// value comes from an `out` statement inside it.
func (p *parser) parseBlockExpr() (*ast.BlockExpr, error) {
	t := p.advance() // `from`
	p.fromDepth++
	body, err := p.parseBlock()
	p.fromDepth--
	if err != nil {
		return nil, err
	}
	if p.interpDepth > 0 {
		return nil, fmt.Errorf("buzz: line %d:%d: %w", t.Line, t.Col, errBlockInHole)
	}
	return &ast.BlockExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Body: body}, nil
}

// parseLoopLabel parses the optional `:name` a loop header may carry between its
// clause and its body (`while (i < 100) :here { ... }`), which `break name` and
// `continue name` then target.
func (p *parser) parseLoopLabel() (string, error) {
	if !p.check(token.Colon) {
		return "", nil
	}
	p.advance()
	nameTok, err := p.eatIdent()
	if err != nil {
		return "", err
	}
	return nameTok.Val, nil
}

// parseLoopTargetLabel parses the optional loop name after `break`/`continue`.
// Upstream writes the target bare (`break here;`), without the declaration's
// colon.
func (p *parser) parseLoopTargetLabel() string {
	if !p.check(token.Ident) {
		return ""
	}
	return p.advance().Val
}

// parseIfCond parses the condition of either form of if: `(cond)`, `(opt -> name)`
// or `(expr as name: Type)`. The name is empty for a plain condition.
func (p *parser) parseIfCond() (ast.Node, string, error) {
	if _, err := p.eat(token.LParen); err != nil {
		return nil, "", err
	}
	cond, err := p.parseExpr()
	if err != nil {
		return nil, "", err
	}
	bindName := ""
	if p.check(token.Arrow) {
		p.advance()
		id, err := p.eatBindingIdent()
		if err != nil {
			return nil, "", err
		}
		bindName = id.Val
	} else if as, ok := cond.(*ast.AsExpr); ok && !as.Optional && p.check(token.Colon) {
		// parseExpr already read `as name` as a cast to a type called name. Splitting
		// it yields `expr as? Type -> name`, so the arrow form covers both.
		if strings.ContainsAny(as.TypeName, "[]{}?\\(), >") {
			return nil, "", fmt.Errorf("buzz: line %d:%d: expected an identifier before ':' in an `as` binding, got the type %q", as.Pos.Line, as.Pos.Col, as.TypeName)
		}
		p.advance() // ':'
		typStr, err := p.readRuntimeType()
		if err != nil {
			return nil, "", err
		}
		bindName = as.TypeName
		cond = &ast.AsExpr{Pos: as.Pos, Expr: as.Expr, TypeName: typStr, Optional: true}
	}
	if _, err := p.eat(token.RParen); err != nil {
		return nil, "", err
	}
	return cond, bindName, nil
}

// parseParenCond parses a parenthesized condition: ( expr ).
func (p *parser) parseParenCond() (ast.Node, error) {
	if _, err := p.eat(token.LParen); err != nil {
		return nil, err
	}
	cond, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.eat(token.RParen); err != nil {
		return nil, err
	}
	return cond, nil
}

func (p *parser) parseFunDecl() (*ast.FunDecl, error) {
	t, _ := p.eat(token.Fun)
	nameTok, err := p.eatBindingIdent()
	if err != nil {
		return nil, err
	}
	tps, err := p.typeParamList()
	if err != nil {
		return nil, err
	}
	fr, err := p.parseFunRest(false)
	if err != nil {
		return nil, err
	}
	return &ast.FunDecl{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Name: nameTok.Val, TypeParams: tps, Params: fr.params, ParamAnnots: fr.paramAnnots, ParamDefaults: fr.paramDefaults, RetAnnot: fr.retAnnot, ErrAnnot: fr.errAnnot, YieldAnnot: fr.yieldAnnot, Body: fr.body, Doc: t.Doc}, nil
}

// parseExternFunDecl parses `extern fun name(params) > T;`, the signature of a
// function the HOST implements, with a semicolon where a body would be. It is
// how upstream Buzz gives its native stdlib types (`export extern fun
// dump(value: any) > void;`), and the same declaration types magus's host
// modules: the checker gets a real signature instead of Unknown, and the runtime
// resolves the name against the binding the host already installed.
func (p *parser) parseExternFunDecl() (*ast.FunDecl, error) {
	t := p.advance() // `extern`
	if _, err := p.eat(token.Fun); err != nil {
		return nil, err
	}
	nameTok, err := p.eatBindingIdent()
	if err != nil {
		return nil, err
	}
	tps, err := p.typeParamList()
	if err != nil {
		return nil, err
	}
	fr, err := p.parseFunRest(true)
	if err != nil {
		return nil, err
	}
	return &ast.FunDecl{Pos: ast.Pos{Line: t.Line, Col: t.Col}, IsExtern: true, Name: nameTok.Val, TypeParams: tps, Params: fr.params, ParamAnnots: fr.paramAnnots, ParamDefaults: fr.paramDefaults, RetAnnot: fr.retAnnot, ErrAnnot: fr.errAnnot, YieldAnnot: fr.yieldAnnot, Doc: t.Doc}, nil
}

// parseTestDecl parses `test "name" { body }`. The name is a string literal, as
// in upstream Buzz (tests/behavior/testing.buzz). The leading `test` is consumed
// as the soft keyword (it lexes as an identifier; see parseStmt for why).
func (p *parser) parseTestDecl() (*ast.TestDecl, error) {
	t := p.advance() // `test`
	nameTok, err := p.eat(token.String)
	if err != nil {
		return nil, err
	}
	body, err := p.parseBlock()
	if err != nil {
		return nil, err
	}
	return &ast.TestDecl{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Name: nameTok.Val, Body: body}, nil
}

// parseMatch parses `match (subject) { c1, c2 -> body, else -> body, }`. It serves
// the statement and expression forms alike; the caller decides what to do with the
// value (parseStmt wraps it in an ExprStmt, which discards it).
//
// A body is a block when `{` follows the arrow and an expression otherwise. That
// makes `-> { ... }` always a block, never a map literal -- the same ambiguity
// upstream resolves the same way.
func (p *parser) parseMatch() (*ast.MatchExpr, error) {
	if err := p.enter("match"); err != nil {
		return nil, err
	}
	defer p.leave()
	t := p.advance() // `match`
	if _, err := p.eat(token.LParen); err != nil {
		return nil, err
	}
	subject, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if _, err := p.eat(token.RParen); err != nil {
		return nil, err
	}
	if _, err := p.eat(token.LBrace); err != nil {
		return nil, err
	}
	out := &ast.MatchExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Subject: subject}
	for !p.check(token.RBrace) && !p.check(token.EOF) {
		var branch ast.MatchBranch
		// `else` takes no conditions; every other arm carries one or more, comma
		// separated, before the arrow.
		if p.check(token.Else) {
			p.advance()
		} else {
			for {
				cond, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				branch.Conds = append(branch.Conds, cond)
				if !p.check(token.Comma) {
					break
				}
				p.advance()
			}
		}
		if _, err := p.eat(token.Arrow); err != nil {
			return nil, err
		}
		if p.check(token.LBrace) {
			body, err := p.parseBlock()
			if err != nil {
				return nil, err
			}
			branch.Body = body
		} else {
			body, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			branch.Body = body
		}
		out.Branches = append(out.Branches, branch)
		// Arms are comma separated, and a trailing comma before `}` is allowed.
		if p.check(token.Comma) {
			p.advance()
		}
	}
	if _, err := p.eat(token.RBrace); err != nil {
		return nil, err
	}
	return out, nil
}

// parseProtocolDecl parses `protocol Name { fun sig; mut fun sig; }` into an
// ObjectDecl carrying only method signatures. Bodies are not allowed and none is
// parsed: a protocol names an interface, so every member is a bare signature
// terminated by a semicolon, exactly like `extern fun`.
func (p *parser) parseProtocolDecl() (*ast.ObjectDecl, error) {
	t := p.advance() // `protocol`
	nameTok, err := p.eatBindingIdent()
	if err != nil {
		return nil, err
	}
	if _, err := p.eat(token.LBrace); err != nil {
		return nil, err
	}
	decl := &ast.ObjectDecl{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Name: nameTok.Val, IsProtocol: true}
	for !p.check(token.RBrace) && !p.check(token.EOF) {
		// `mut fun` marks a method that mutates its receiver. It constrains the
		// implementor, not the signature, so consume it and parse the rest normally.
		if p.check(token.Mut) && p.peekAt(1).Kind == token.Fun {
			p.advance()
		}
		if !p.check(token.Fun) {
			return nil, fmt.Errorf("buzz: line %d:%d: a protocol member must be a `fun` signature", p.peek().Line, p.peek().Col)
		}
		ft := p.advance() // `fun`
		mName, err := p.eatBindingIdent()
		if err != nil {
			return nil, err
		}
		tps, err := p.typeParamList()
		if err != nil {
			return nil, err
		}
		// parseFunRest(true) is the signature-only form `extern fun` uses: params and
		// return annotation, no body.
		fr, err := p.parseFunRest(true)
		if err != nil {
			return nil, err
		}
		decl.Methods = append(decl.Methods, &ast.FunDecl{
			Pos: ast.Pos{Line: ft.Line, Col: ft.Col}, Name: mName.Val, TypeParams: tps,
			Params: fr.params, ParamAnnots: fr.paramAnnots, ParamDefaults: fr.paramDefaults,
			RetAnnot: fr.retAnnot, ErrAnnot: fr.errAnnot, YieldAnnot: fr.yieldAnnot,
		})
		p.optSemicolon()
	}
	if _, err := p.eat(token.RBrace); err != nil {
		return nil, err
	}
	p.optSemicolon()
	return decl, nil
}

func (p *parser) parseObjectDecl() (*ast.ObjectDecl, error) {
	t, _ := p.eat(token.Object)
	// `object<A, B> Name` declares conformance to protocols A and B. Note this is
	// BEFORE the name and uses plain angle brackets, which is what distinguishes it
	// from the `object Name::<K, V>` type parameters handled below.
	var conforms []string
	if p.check(token.Lt) {
		p.advance()
		for {
			id, err := p.eatBindingIdent()
			if err != nil {
				return nil, err
			}
			name := id.Val
			// `object<mod\Proto>` names a protocol another module declares.
			for p.check(token.Backslash) {
				p.advance()
				seg, err := p.eatBindingIdent()
				if err != nil {
					return nil, err
				}
				name += `\` + seg.Val
			}
			conforms = append(conforms, name)
			if !p.check(token.Comma) {
				break
			}
			p.advance()
		}
		if _, err := p.eat(token.Gt); err != nil {
			return nil, err
		}
	}
	nameTok, err := p.eatBindingIdent()
	if err != nil {
		return nil, err
	}
	// `object Payload::<K, V>` declares type parameters. They are erased like a
	// generic function's, so the object's identity stays its bare name. The names
	// are kept only so the checker does not report a field typed `K` as undefined.
	tps, err := p.typeParamList()
	if err != nil {
		return nil, err
	}
	if _, err := p.eat(token.LBrace); err != nil {
		return nil, err
	}
	decl := &ast.ObjectDecl{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Name: nameTok.Val, Conforms: conforms, TypeParams: tps}
	for !p.check(token.RBrace) && !p.check(token.EOF) {
		// `static` marks a member that lives on the type rather than an instance:
		// `static fun` is a method called as Foo.make() with no receiver, and a
		// static field is one mutable value shared by every instance. It is not a
		// keyword here (it lexes as an identifier), so match it by value; that is
		// unambiguous because `static` is reserved and so can never be a member name.
		isStatic := false
		if p.check(token.Ident) && p.peek().Val == "static" {
			p.advance()
			isStatic = true
		}
		// `mut fun` declares a method that mutates the receiver. Mutation is enforced
		// on the receiver value at runtime (an immutable instance rejects field
		// writes), so the modifier is consumed here and the method parsed normally.
		if p.check(token.Mut) && p.peekAt(1).Kind == token.Fun {
			p.advance()
		}
		// `extern fun` inside an object declares a method the HOST binds, with a
		// semicolon where a body would be: the same form and meaning top-level
		// `extern fun` already has. It is what lets a namespace the runtime assembles
		// (`magus\\cache.remote(...)`) be DECLARED: Buzz has no nested namespace, so
		// such a group is an object reached through the module, and without this its
		// methods could only be declared by giving them a fake body that never runs.
		if p.check(token.Ident) && p.peek().Val == "extern" && p.peekAt(1).Kind == token.Fun {
			method, err := p.parseExternFunDecl()
			if err != nil {
				return nil, err
			}
			method.IsStatic = isStatic
			decl.Methods = append(decl.Methods, method)
			p.optSemicolon()
			continue
		}
		if p.check(token.Fun) {
			method, err := p.parseFunDecl()
			if err != nil {
				return nil, err
			}
			method.IsStatic = isStatic
			decl.Methods = append(decl.Methods, method)
			p.optSemicolon()
			continue
		}
		nameTok, err := p.eatBindingIdent()
		if err != nil {
			return nil, err
		}
		field := ast.ObjField{Name: nameTok.Val}
		if p.check(token.Colon) {
			p.advance()
			ta, e := p.readType()
			if e != nil {
				return nil, e
			}
			field.TypeAnnot = ta
		}
		if p.check(token.Assign) {
			p.advance()
			def, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			field.Default = def
		}
		if isStatic {
			decl.StaticFields = append(decl.StaticFields, field)
		} else {
			decl.Fields = append(decl.Fields, field)
		}
		if p.check(token.Comma) || p.check(token.Semicolon) {
			p.advance()
		}
	}
	if _, err := p.eat(token.RBrace); err != nil {
		return nil, err
	}
	return decl, nil
}

func (p *parser) parseEnumDecl() (*ast.EnumDecl, error) {
	t, _ := p.eat(token.Enum)
	// Backing type: `enum<str> Name`. It precedes the name, so it is read before
	// eatBindingIdent rather than alongside the other type annotations.
	var backing string
	if p.check(token.Lt) {
		p.advance()
		bt, err := p.readType()
		if err != nil {
			return nil, err
		}
		if _, err := p.eat(token.Gt); err != nil {
			return nil, err
		}
		backing = bt
	}
	nameTok, err := p.eatBindingIdent()
	if err != nil {
		return nil, err
	}
	if p.check(token.LParen) {
		p.advance()
		if err := p.skipType(); err != nil {
			return nil, err
		}
		if _, err := p.eat(token.RParen); err != nil {
			return nil, err
		}
	}
	if _, err := p.eat(token.LBrace); err != nil {
		return nil, err
	}
	decl := &ast.EnumDecl{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Name: nameTok.Val, Backing: backing}
	for !p.check(token.RBrace) && !p.check(token.EOF) {
		caseTok, err := p.eatBindingIdent()
		if err != nil {
			return nil, err
		}
		var val ast.Node
		if p.check(token.Assign) {
			p.advance()
			if val, err = p.parseExpr(); err != nil {
				return nil, err
			}
		}
		decl.Cases = append(decl.Cases, caseTok.Val)
		decl.Values = append(decl.Values, val)
		if p.check(token.Comma) || p.check(token.Semicolon) {
			p.advance()
		}
	}
	rbrace, err := p.eat(token.RBrace)
	if err != nil {
		return nil, err
	}
	// Upstream E20 (Parser.zig enumDeclaration). A case-less enum has no value a
	// variable of its type could hold.
	if len(decl.Cases) == 0 {
		return nil, fmt.Errorf("buzz: line %d:%d: enum %s must have at least one case", rbrace.Line, rbrace.Col, decl.Name)
	}
	return decl, nil
}

func (p *parser) parseExprOrAssign() (ast.Node, error) {
	node, err := p.parseAssignTail()
	if err != nil {
		return nil, err
	}
	if err := p.endStmt(); err != nil {
		return nil, err
	}
	return node, nil
}

func (p *parser) parseBlock() (*ast.BlockStmt, error) {
	if err := p.enter("block"); err != nil {
		return nil, err
	}
	defer p.leave()
	t, err := p.eat(token.LBrace)
	if err != nil {
		return nil, err
	}
	block := &ast.BlockStmt{Pos: ast.Pos{Line: t.Line, Col: t.Col}}
	for !p.check(token.RBrace) && !p.check(token.EOF) {
		s, err := p.parseStmt()
		if err != nil {
			return nil, err
		}
		if s != nil {
			block.Stmts = append(block.Stmts, s)
		}
	}
	if _, err := p.eat(token.RBrace); err != nil {
		return nil, err
	}
	return block, nil
}

// ---- expression precedence climbing ----

func (p *parser) parseExpr() (ast.Node, error) { return p.parseOr() }

// parseRange sits between comparison and additive, so `..` binds TIGHTER than
// `==`: upstream writes `range == 0..10`, which at a looser precedence would
// parse as `(range == 0)..10` and range a bool.
func (p *parser) parseRange() (ast.Node, error) {
	left, err := p.parseAdditive()
	if err != nil {
		return nil, err
	}
	if p.check(token.DotDot) {
		t := p.advance()
		right, err := p.parseAdditive()
		if err != nil {
			return nil, err
		}
		return &ast.RangeExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Lo: left, Hi: right}, nil
	}
	return left, nil
}

// parseCoalesce parses `??` at upstream Buzz's Precedence.NullCoalescing, which
// sits BETWEEN Term (`+`/`-`) and Bitwise, so `sum + resume f ?? 0` is
// `sum + (resume f ?? 0)`, not `(sum + resume f) ?? 0`.
//
// It used to sit above `or`, looser than every binary operator, which made the
// upstream idiom "coalesce a nullable right where it is used" a runtime error:
// the `+` saw the null before the `??` could replace it
// (tests/behavior/generics.buzz, "Generic with fibers"). `typeof` shares this
// level upstream and belongs here too when it lands.
func (p *parser) parseCoalesce() (ast.Node, error) {
	defer p.unwind(p.depth)
	left, err := p.parseBitwise()
	if err != nil {
		return nil, err
	}
	for p.check(token.Coalesce) {
		if err := p.enter("operator chain"); err != nil {
			return nil, err
		}
		t := p.advance()
		right, err := p.parseBitwise()
		if err != nil {
			return nil, err
		}
		left = &ast.BinaryExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Op: "??", Left: left, Right: right}
	}
	return left, nil
}

func (p *parser) parseOr() (ast.Node, error) {
	defer p.unwind(p.depth)
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.check(token.Or) {
		if err := p.enter("operator chain"); err != nil {
			return nil, err
		}
		t := p.advance()
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = &ast.BinaryExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Op: "or", Left: left, Right: right}
	}
	return left, nil
}

func (p *parser) parseAnd() (ast.Node, error) {
	defer p.unwind(p.depth)
	left, err := p.parseEquality()
	if err != nil {
		return nil, err
	}
	for p.check(token.And) {
		if err := p.enter("operator chain"); err != nil {
			return nil, err
		}
		t := p.advance()
		right, err := p.parseEquality()
		if err != nil {
			return nil, err
		}
		left = &ast.BinaryExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Op: "and", Left: left, Right: right}
	}
	return left, nil
}

func (p *parser) parseEquality() (ast.Node, error) {
	defer p.unwind(p.depth)
	left, err := p.parseComparison()
	if err != nil {
		return nil, err
	}
	for p.check(token.Eq) || p.check(token.Neq) {
		if err := p.enter("operator chain"); err != nil {
			return nil, err
		}
		t := p.advance()
		op := "=="
		if t.Kind == token.Neq {
			op = "!="
		}
		right, err := p.parseComparison()
		if err != nil {
			return nil, err
		}
		left = &ast.BinaryExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Op: op, Left: left, Right: right}
	}
	return left, nil
}

func (p *parser) parseComparison() (ast.Node, error) {
	defer p.unwind(p.depth)
	left, err := p.parseRange()
	if err != nil {
		return nil, err
	}
	for {
		switch k := p.peek().Kind; {
		case k == token.Lt, k == token.Gt, k == token.Le, k == token.Ge, k == token.Is, k == token.As:
			if err := p.enter("operator chain"); err != nil {
				return nil, err
			}
		}
		switch p.peek().Kind {
		case token.Lt, token.Gt, token.Le, token.Ge:
			var op string
			switch p.peek().Kind {
			case token.Lt:
				op = "<"
			case token.Gt:
				op = ">"
			case token.Le:
				op = "<="
			case token.Ge:
				op = ">="
			}
			t := p.advance()
			right, err := p.parseRange()
			if err != nil {
				return nil, err
			}
			left = &ast.BinaryExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Op: op, Left: left, Right: right}
		case token.Is:
			t := p.advance()
			// readType, not eatIdent: upstream tests `x is [int]`, `x is {str: int}`,
			// `x is int?`, `x is a\Hello`, and `x is fun (id: int) > int`. A bare
			// identifier covers none of those. `as` one case below already reads the
			// full type; `is` had simply never been widened to match it.
			typStr, err := p.readRuntimeType()
			if err != nil {
				return nil, err
			}
			left = &ast.IsExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Expr: left, TypeName: typStr}
		case token.As:
			t := p.advance()
			optional := false
			if p.check(token.Question) { // `as?` — null on mismatch (upstream Buzz)
				p.advance()
				optional = true
			} else if p.check(token.Bang) {
				// `as!` — force the cast, raise on mismatch. That is already what a
				// bare `as` does here, so this only accepts the spelling: upstream
				// distinguishes them because its bare `as` is statically checked,
				// while gopherbuzz resolves the cast at runtime either way.
				p.advance()
			}
			typStr, err := p.readRuntimeType()
			if err != nil {
				return nil, err
			}
			left = &ast.AsExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Expr: left, TypeName: typStr, Optional: optional}
		default:
			return left, nil
		}
	}
}

func (p *parser) parseAdditive() (ast.Node, error) {
	defer p.unwind(p.depth)
	left, err := p.parseCoalesce()
	if err != nil {
		return nil, err
	}
	for p.check(token.Plus) || p.check(token.Minus) {
		if err := p.enter("operator chain"); err != nil {
			return nil, err
		}
		t := p.advance()
		op := "+"
		if t.Kind == token.Minus {
			op = "-"
		}
		right, err := p.parseCoalesce()
		if err != nil {
			return nil, err
		}
		left = &ast.BinaryExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Op: op, Left: left, Right: right}
	}
	return left, nil
}

// parseBitwise parses `&`, `|`, and `^` at one shared level, which is upstream
// Buzz's Precedence.Bitwise: tighter than `+`/`-`, looser than the shifts. An
// `&` only reaches here in infix position; the prefix `&call()` fiber form is
// parsed by parseUnary, so the two uses never compete.
func (p *parser) parseBitwise() (ast.Node, error) {
	defer p.unwind(p.depth)
	left, err := p.parseShift()
	if err != nil {
		return nil, err
	}
	for {
		var op string
		switch p.peek().Kind {
		case token.Amp:
			op = "&"
		case token.Pipe:
			op = "|"
		case token.Caret:
			op = "^"
		default:
			return left, nil
		}
		if err := p.enter("operator chain"); err != nil {
			return nil, err
		}
		t := p.advance()
		right, err := p.parseShift()
		if err != nil {
			return nil, err
		}
		left = &ast.BinaryExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Op: op, Left: left, Right: right}
	}
}

func (p *parser) parseShift() (ast.Node, error) {
	defer p.unwind(p.depth)
	left, err := p.parseMultiplicative()
	if err != nil {
		return nil, err
	}
	for {
		var op string
		switch p.peek().Kind {
		case token.Shl:
			op = "<<"
		case token.Shr:
			op = ">>"
		default:
			return left, nil
		}
		if err := p.enter("operator chain"); err != nil {
			return nil, err
		}
		t := p.advance()
		right, err := p.parseMultiplicative()
		if err != nil {
			return nil, err
		}
		left = &ast.BinaryExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Op: op, Left: left, Right: right}
	}
}

func (p *parser) parseMultiplicative() (ast.Node, error) {
	defer p.unwind(p.depth)
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	for {
		var op string
		switch p.peek().Kind {
		case token.Star:
			op = "*"
		case token.Slash:
			op = "/"
		case token.Percent:
			op = "%"
		default:
			return left, nil
		}
		if err := p.enter("operator chain"); err != nil {
			return nil, err
		}
		t := p.advance()
		right, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		left = &ast.BinaryExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Op: op, Left: left, Right: right}
	}
}

func (p *parser) parseUnary() (ast.Node, error) {
	switch t := p.peek(); {
	case t.Kind == token.Bang, t.Kind == token.Minus, t.Kind == token.Tilde,
		t.Kind == token.Resume, t.Kind == token.Resolve, t.Kind == token.Yield,
		t.Kind == token.Ident && t.Val == "typeof" && !t.At:
		if err := p.enter("unary operator"); err != nil {
			return nil, err
		}
		defer p.leave()
	}
	// `<T>` in PREFIX position is a type used as a value. Upstream gives Less both
	// a prefix handler (typeExpression) and an infix one (comparison); reaching
	// this function at all means nothing preceded the `<`, so it cannot be the
	// comparison operator and the two uses never compete.
	if p.check(token.Lt) {
		t := p.advance()
		annot, err := p.readRuntimeType()
		if err != nil {
			return nil, err
		}
		if _, err := p.eat(token.Gt); err != nil {
			return nil, fmt.Errorf("buzz: line %d:%d: expected '>' after the type in a type expression", t.Line, t.Col)
		}
		return &ast.TypeExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Annot: annot}, nil
	}
	// An expression-position `match (...) { ... }`, which yields the selected
	// branch's value.
	if p.peek().Kind == token.Ident && p.peek().Val == "match" && !p.peek().At && p.peekAt(1).Kind == token.LParen {
		return p.parseMatch()
	}
	// `typeof x`. A reserved word rather than a token kind, so match it the same
	// contextual way `extern fun` is matched.
	if p.peek().Kind == token.Ident && p.peek().Val == "typeof" && !p.peek().At {
		t := p.advance()
		operand, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return &ast.TypeOfExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Operand: operand}, nil
	}
	// `mut` marks a list, map, or object literal as mutable. Collections are
	// immutable by default in Buzz; only a mut value may be mutated in place.
	if p.check(token.Mut) {
		t := p.advance()
		expr, err := p.parsePostfix()
		if err != nil {
			return nil, err
		}
		switch e := expr.(type) {
		case *ast.ListExpr:
			e.Mut = true
		case *ast.MapExpr:
			e.Mut = true
		case *ast.ObjectLit:
			e.Mut = true
		default:
			return nil, fmt.Errorf("buzz: line %d:%d: 'mut' must precede a list, map, or object literal", t.Line, t.Col)
		}
		return expr, nil
	}
	if p.check(token.Bang) || p.check(token.Minus) || p.check(token.Tilde) {
		t := p.advance()
		op := "!"
		switch t.Kind {
		case token.Minus:
			op = "-"
		case token.Tilde:
			op = "~"
		}
		operand, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return &ast.UnaryExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Op: op, Operand: operand}, nil
	}
	// &call(args) — fiber creation
	if p.check(token.Amp) {
		t := p.advance()
		expr, err := p.parsePostfix()
		if err != nil {
			return nil, err
		}
		call, ok := expr.(*ast.CallExpr)
		if !ok {
			return nil, fmt.Errorf("buzz: line %d:%d: '&' must be applied to a function call", t.Line, t.Col)
		}
		return &ast.FiberExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Call: call}, nil
	}
	// resume fiber
	if p.check(token.Resume) {
		t := p.advance()
		operand, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return &ast.ResumeExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Fiber: operand}, nil
	}
	// resolve fiber
	if p.check(token.Resolve) {
		t := p.advance()
		operand, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return &ast.ResolveExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Fiber: operand}, nil
	}
	// yield expr — suspends the fiber (or is dismissed outside one).
	//
	// KNOWN CONFORMANCE GAP: upstream Buzz parses `yield` as a .Primary-precedence
	// prefix, so `yield a + b` means `(yield a) + b`; gopherbuzz consumes the full
	// expression (`yield (a + b)`). The clean fix (parseUnary here) is blocked on a
	// separate VM bug: resuming a fiber whose `yield` sits mid-expression (pending
	// stack ops after it) yields null for the resumed sub-expression, so
	// `(yield a) + b` would error at runtime — which would make gopherbuzz reject a
	// program upstream accepts, violating the superset invariant. Fix the resume
	// continuation first, then narrow this to parseUnary. Until then, write
	// `yield (a + b)` for an unambiguous, cross-runtime-identical result.
	if p.check(token.Yield) {
		t := p.advance()
		operand, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		return &ast.YieldExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Value: operand}, nil
	}
	return p.parsePostfix()
}

func (p *parser) parsePostfix() (ast.Node, error) {
	node, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	// pendingTypeArg carries a `::<T>` generic argument from where it is parsed
	// to the call `(` that immediately follows, so it lands on that CallExpr.
	pendingTypeArg := ""
	// optionalRecv is set by a `?` that introduces the next hop (`a?.b`, `a?[i]`)
	// and consumed by that hop, which then yields null instead of erroring when
	// its receiver is null.
	optionalRecv := false
	defer p.unwind(p.depth)
	for {
		switch k := p.peek().Kind; {
		case k == token.Dot, k == token.Backslash, k == token.Bang, k == token.LParen, k == token.LBracket,
			k == token.Colon && p.peekAt(1).Kind == token.Colon && p.peekAt(2).Kind == token.Lt:
			if err := p.enter("postfix chain"); err != nil {
				return nil, err
			}
		}
		switch p.peek().Kind {
		case token.Question:
			// Only `?.` and `?[` are postfix optional-chaining markers; a bare `?`
			// belongs to a type annotation or a ternary the caller handles.
			if next := p.peekAt(1).Kind; next != token.Dot && next != token.LBracket {
				return node, nil
			}
			p.advance()
			optionalRecv = true
		case token.Dot:
			// `callMe .{ ... }`: the parentheses around a lone anonymous-object
			// argument may be omitted. A `.` followed by `{` is never member
			// access, so the shape is unambiguous.
			if p.peekAt(1).Kind == token.LBrace {
				t := p.advance()
				arg, err := p.parseAnonObjectLit()
				if err != nil {
					return nil, err
				}
				node = &ast.CallExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Callee: node, Args: []ast.Node{arg}}
				continue
			}
			t := p.advance()
			// Tuple element access: `t.0`. A tuple is an anonymous object whose
			// fields are named by their decimal index (see parseAnonObjectLit), so
			// the numeric member IS the field name; `t.0` and `t.@"0"` are the same
			// lookup. The lexer emits Dot then Int here rather than a leading-dot
			// float, which is what makes the shape unambiguous.
			nameTok, tupleIndex := p.peek(), false
			if nameTok.Kind == token.Int {
				// Only the plain decimal digits 0..3 are an index, and the check is on
				// the RAW spelling: upstream rejects `t.0b10`, `t.0x10` and `t.0_0`
				// even where they denote an in-range index. Token.Val keeps the source
				// text, so comparing it is what makes that distinction possible.
				if !validTupleIndex(nameTok.Val) {
					return nil, fmt.Errorf("buzz: line %d:%d: tuple index shorthand accepts only 0, 1, 2 or 3, got %q", nameTok.Line, nameTok.Col, nameTok.Val)
				}
				p.advance()
				tupleIndex = true
			} else {
				var err error
				if nameTok, err = p.eatIdent(); err != nil {
					return nil, err
				}
			}
			node = &ast.MemberExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Object: node, Name: nameTok.Val, OptionalRecv: optionalRecv, TupleIndex: tupleIndex}
			optionalRecv = false
		case token.Backslash:
			// Namespace access: std\print. Resolves a member of an imported module,
			// which is the same machinery as `.` member access on the module value.
			t := p.advance()
			nameTok, err := p.eatIdent()
			if err != nil {
				return nil, err
			}
			member := &ast.MemberExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Object: node, Name: nameTok.Val, Namespaced: true}
			// A nested alias (`as x\y`) is used by `x\y\name`, which marks only x above.
			if len(p.importUsage) > 0 {
				p.markImportUsed(nestedPath(member))
			}
			node = member
		case token.Bang:
			// Postfix force-unwrap: operand!. A lone '!' here (not '!=') unwraps an
			// optional, erroring at runtime if the value is null.
			t := p.advance()
			node = &ast.ForceExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Operand: node}
		case token.Colon:
			// Generic call type arguments: foo::<T>(args) / buf.readZAt::<f64>(...).
			// Upstream Buzz attaches explicit type arguments to a generic
			// function/method call. The VM tracks types dynamically and ignores
			// them, but the static checker needs the hint: capture it and attach it
			// to the following '(' call so the call's result type is known. A lone
			// ':' here is not otherwise meaningful in postfix position.
			if p.peekAt(1).Kind != token.Colon || p.peekAt(2).Kind != token.Lt {
				return node, nil
			}
			p.advance() // first ':'
			p.advance() // second ':'
			pendingTypeArg, err = p.readGenericArg()
			if err != nil {
				return nil, err
			}
		case token.LParen:
			t := p.advance()
			// Upstream parses `zdef("lib", "<decls>")` as a STATEMENT (Parser.zig
			// zdefStatement consumes `( String , String )` itself), so its arguments
			// never pass through argumentList and the "every argument after the first
			// must be labeled" rule below cannot apply to them. gopherbuzz keeps zdef an
			// ordinary call and lowers it in zdef_decl.go instead, which without this
			// exemption would reject upstream's own FFI source for breaking a rule
			// upstream does not enforce there.
			zdefCallee, isIdent := node.(*ast.IdentExpr)
			args, names, err := p.parseArgList(isIdent && zdefCallee.Name == "zdef")
			if err != nil {
				return nil, err
			}
			if _, err := p.eat(token.RParen); err != nil {
				return nil, err
			}
			node = &ast.CallExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Callee: node, Args: args, ArgNames: names, TypeArg: pendingTypeArg}
			pendingTypeArg = ""
			// Inline catch (upstream Buzz): `call(args) catch default`. If the call
			// throws, the expression yields `default` instead. The default is a full
			// expression and the error is not bound, matching upstream's call suffix.
			if p.check(token.Catch) {
				ct := p.advance()
				// `call() catch void` swallows the error and yields nothing. `void`
				// is a type keyword, not an expression, so it is matched here rather
				// than left to parseExpr; null is what "nothing" is at runtime.
				var def ast.Node
				if p.check(token.Void) {
					vt := p.advance()
					def = &ast.NullLit{Pos: ast.Pos{Line: vt.Line, Col: vt.Col}}
				} else {
					d, err := p.parseExpr()
					if err != nil {
						return nil, err
					}
					def = d
				}
				return &ast.CatchExpr{Pos: ast.Pos{Line: ct.Line, Col: ct.Col}, Expr: node, Default: def}, nil
			}
		case token.LBracket:
			t := p.advance()
			// Checked subscript: object[?index] yields null on an out-of-bounds index.
			optional := false
			if p.check(token.Question) {
				p.advance()
				optional = true
			}
			idx, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			if _, err := p.eat(token.RBracket); err != nil {
				return nil, err
			}
			node = &ast.IndexExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Object: node, Index: idx, Optional: optional, OptionalRecv: optionalRecv}
			optionalRecv = false
		case token.LBrace:
			// `Name{...}` and the upstream-qualified `ns\Name{...}` are object
			// literals. A namespaced type parses as a MemberExpr (`config\Bind`);
			// the literal keeps the qualifier so a module's private `Bind` cannot
			// stand in for the one `config` exports.
			var typeName, namespace string
			switch n := node.(type) {
			case *ast.IdentExpr:
				typeName = n.Name
			case *ast.MemberExpr:
				typeName = n.Name
				namespace = qualifierText(n.Object)
			default:
				return node, nil
			}
			lit, err := p.parseObjectLitNamed(typeName)
			if err != nil {
				return nil, err
			}
			lit.Namespace = namespace
			lit.TypeArgs = pendingTypeArg
			pendingTypeArg = ""
			node = lit
		default:
			return node, nil
		}
	}
}

// parseArgList parses call arguments, positional or labeled (upstream Buzz's
// `name: expr` named arguments — an identifier immediately followed by a
// colon). The names slice is nil when every argument is positional.
//
// statementForm exempts the list from the strict labeling rule, for a callee
// upstream parses as its own statement rather than as a call (see the zdef note
// at the call site).
func (p *parser) parseArgList(statementForm bool) ([]ast.Node, []string, error) {
	var args []ast.Node
	var names []string
	sawName := false
	for !p.check(token.RParen) && !p.check(token.EOF) {
		// A zdef block is a backtick string full of braces, which the scanner splits
		// as an interpolation. Upstream hands the token to its FFI parser, so take the
		// written text. Only a zdef callee reaches here.
		if statementForm && p.check(token.InterpStr) && p.peek().Val != "" {
			t := p.advance()
			args = append(args, &ast.StringLit{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Val: t.Val})
			names = append(names, "")
			if !p.check(token.Comma) {
				break
			}
			p.advance()
			continue
		}
		name := ""
		// `ident :` is a label, but `ident ::` opens a generic call argument
		// (count::<int>(...)), so the second colon has to be excluded or every
		// generic call nested inside another call's arguments is misread as a label.
		if p.check(token.Ident) && p.peekAt(1).Kind == token.Colon && p.peekAt(2).Kind != token.Colon {
			name = p.advance().Val
			p.advance() // ':'
			sawName = true
		}
		arg, err := p.parseExpr()
		if err != nil {
			return nil, nil, err
		}
		// Strict parity: upstream Buzz requires every argument after the first to be
		// labeled. A bare identifier counts as an implicit same-name label
		// (`f(a, b)` == `f(a, b: b)`); any other unlabeled expression (literal,
		// call, …) past the first arg is rejected. Resolving the implicit label
		// against the callee's params is left to the checker (and is impossible for
		// host bindings), so this enforces only the syntactic rule upstream's parser
		// applies.
		if p.strict && !statementForm && len(args) > 0 && name == "" {
			if _, isIdent := arg.(*ast.IdentExpr); !isIdent {
				p.findings = append(p.findings, unlabeledArg(arg, len(args)+1))
			}
		}
		args = append(args, arg)
		names = append(names, name)
		if !p.check(token.Comma) {
			break
		}
		p.advance()
	}
	if !sawName {
		names = nil
	}
	return args, names, nil
}

// parseIntLit reads an int token's spelling as upstream's Scanner does: 0x is
// hex, 0b is binary, anything else decimal, so a leading 0 is never octal.
// The token holds no sign. A magnitude up to 2^64-1 parses, held as its bits:
// the checker types the literal, and refuses one past 48 bits unless a sized
// type takes it. Past 64 bits is strconv.ErrRange.
func parseIntLit(raw string) (int64, error) {
	digits, base := strings.ReplaceAll(raw, "_", ""), 10
	if rest, ok := strings.CutPrefix(digits, "0x"); ok {
		digits, base = rest, 16
	} else if rest, ok := strings.CutPrefix(digits, "0b"); ok {
		digits, base = rest, 2
	}
	n, err := strconv.ParseUint(digits, base, 64)
	return int64(n), err
}

func (p *parser) parsePrimary() (ast.Node, error) {
	t := p.peek()
	// `from` is a contextual keyword like `test`: it opens a block expression
	// only in the unambiguous `from {` shape, so a variable or field named
	// `from` still parses everywhere else.
	if t.Kind == token.Ident && t.Val == "from" && p.peekAt(1).Kind == token.LBrace {
		return p.parseBlockExpr()
	}
	switch t.Kind {
	case token.If:
		return p.parseIfExpr()
	case token.Dot:
		// Inferred enum case: `.one` with no receiver. Unambiguous in primary
		// position, since member access always has an expression to its left and so
		// never reaches here. Which enum it names is not knowable yet; the checker
		// fills that in from the expected type.
		if p.peekAt(1).Kind == token.LBrace {
			// Anonymous object literal `.{ name = expr }`. Its type is structural, and
			// gopherbuzz has no structural object runtime, but a map already is one:
			// stored keys are reachable as members, so `.{ list = l }.list` works with
			// no new value kind. Fields use `=`, unlike a map literal's `:`.
			p.advance() // '.'
			return p.parseAnonObjectLit()
		}
		if p.peekAt(1).Kind != token.Ident {
			return nil, fmt.Errorf("buzz: line %d:%d: expected an enum case name after '.'", t.Line, t.Col)
		}
		p.advance()
		name := p.advance()
		return &ast.EnumCaseExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Name: name.Val}, nil
	case token.Fun:
		return p.parseFunExpr()
	case token.LBrace:
		return p.parseMapLit()
	case token.LBracket:
		return p.parseListLit()
	case token.String:
		p.advance()
		return &ast.StringLit{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Val: t.Val}, nil
	case token.InterpStr:
		p.advance()
		return p.buildInterp(t)
	case token.Pat:
		p.advance()
		return &ast.PatLit{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Pattern: t.Val}, nil
	case token.Int:
		p.advance()
		n, err := parseIntLit(t.Val)
		if errors.Is(err, strconv.ErrRange) {
			return nil, fmt.Errorf("buzz: line %d:%d: int overflow: %s does not fit 64 bits", t.Line, t.Col, t.Val)
		}
		if err != nil {
			return nil, fmt.Errorf("buzz: line %d:%d: invalid int %q", t.Line, t.Col, t.Val)
		}
		return &ast.IntLit{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Val: n}, nil
	case token.Float:
		p.advance()
		cleaned := strings.ReplaceAll(t.Val, "_", "")
		f, err := strconv.ParseFloat(cleaned, 64)
		if err != nil {
			return nil, fmt.Errorf("buzz: line %d:%d: invalid float %q", t.Line, t.Col, t.Val)
		}
		return &ast.FloatLit{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Val: f}, nil
	case token.True:
		p.advance()
		return &ast.BoolLit{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Val: true}, nil
	case token.False:
		p.advance()
		return &ast.BoolLit{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Val: false}, nil
	case token.Null:
		p.advance()
		return &ast.NullLit{Pos: ast.Pos{Line: t.Line, Col: t.Col}}, nil
	case token.Ident:
		p.advance()
		// This is the single choke point where a bare identifier becomes a reference
		// (as opposed to a binding name, which never routes through parsePrimary):
		// the base of a `.`/`\` chain reaches here too, before the postfix loop
		// decides what to build on top of it, which is what lets this also catch a
		// module used only to construct a namespaced object literal (`ns\Type{...}`,
		// see the LBrace case in parsePostfix), since the identifier is consumed
		// here first and marked used before that later lowering discards it.
		p.markImportUsed(t.Val)
		return &ast.IdentExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Name: t.Val}, nil
	case token.LParen:
		if err := p.enter("parenthesized expression"); err != nil {
			return nil, err
		}
		p.advance()
		expr, err := p.parseExpr()
		p.leave()
		if err != nil {
			return nil, err
		}
		if _, err := p.eat(token.RParen); err != nil {
			return nil, err
		}
		return expr, nil
	default:
		return nil, fmt.Errorf("buzz: line %d:%d: unexpected token %s", t.Line, t.Col, t.Kind)
	}
}

// buildInterp parses each embedded expression source of an interpolation token.
// In a backtick string, a brace run that does not parse stays literal text, so
// Mustache templates and zdef blocks keep their braces. A double-quoted string
// reports the error, since nothing there has a reason to hold unparsable braces.
func (p *parser) buildInterp(t token.Token) (ast.Node, error) {
	if p.interpDepth >= token.MaxInterpDepth {
		return nil, fmt.Errorf("buzz: line %d:%d: interpolation nested too deeply (limit %d)", t.Line, t.Col, token.MaxInterpDepth)
	}
	expr := &ast.InterpExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}}
	// Only lexMultilineString sets Val on an interpolated token, so a non-empty Val
	// identifies a backtick string.
	multiline := t.Val != ""
	// literal re-emits an interpolation as the source text it was written as.
	literal := func(text string) { expr.Parts = append(expr.Parts, ast.InterpPart{Lit: fmt.Sprintf("{%s}", text)}) }
	for _, part := range t.Parts {
		if !part.IsExpr {
			expr.Parts = append(expr.Parts, ast.InterpPart{Lit: part.Text})
			continue
		}
		// Sub-parse the interpolation expression in the same mode as the enclosing
		// parser so strictness is consistent across the program.
		hole, used, err := p.parseInterpPart(part, multiline)
		if err != nil {
			// The block itself parsed, so printing it as text would hide the refusal.
			if multiline && !errors.Is(err, errBlockInHole) {
				literal(part.Text)
				continue
			}
			// A hole inside a hole already carries its own line:col.
			if p.interpDepth > 0 {
				return nil, err
			}
			return nil, fmt.Errorf("buzz: line %d:%d: bad interpolation %q: %w", t.Line, t.Col, clipHole(part.Text), err)
		}
		for _, name := range used {
			p.markImportUsed(name)
		}
		expr.Parts = append(expr.Parts, ast.InterpPart{Expr: hole})
	}
	return expr, nil
}

// clipHole bounds the hole text an error quotes.
func clipHole(text string) string {
	const limit = 60
	if len(text) <= limit {
		return text
	}
	return text[:limit] + "..."
}

// errBlockInHole refuses a `from` block anywhere inside an interpolation, as
// upstream's blockExpression does.
var errBlockInHole = errors.New("block expressions are not allowed inside string interpolation")

// parseInterpPart parses one interpolation as a single expression, so a leading `if`
// is the inline form. It returns the import bindings used rather than marking them:
// a backtick brace run that falls back to text marks nothing.
func (p *parser) parseInterpPart(part token.StringPart, multiline bool) (ast.Node, []string, error) {
	toks, err := (*ParseCache)(nil).tokenize(p.scanner, part.Text)
	if err != nil {
		return nil, nil, err
	}
	shiftTokens(toks, part.Line, part.Col)
	sub := newParser(p.scanner, toks)
	sub.strict = p.strict
	sub.depth = p.depth
	sub.interpDepth = p.interpDepth + 1
	if len(p.importUsage) > 0 {
		sub.importUsage = make(map[string]*importBinding, len(p.importUsage))
		for name := range p.importUsage {
			sub.importUsage[name] = &importBinding{}
		}
	}
	hole, err := sub.parseExpr()
	if err != nil {
		return nil, nil, err
	}
	if t := sub.peek(); t.Kind != token.EOF {
		return nil, nil, fmt.Errorf("buzz: line %d:%d: expected '}' after interpolated expression, got %s", t.Line, t.Col, t.Kind)
	}
	if len(sub.findings) > 0 {
		// A backtick brace run that breaks a rule is text, as one that does not parse is.
		if multiline {
			return nil, nil, sub.findings[0].typeError
		}
		p.findings = append(p.findings, sub.findings...)
	}
	var used []string
	for name, b := range sub.importUsage {
		if b.referenced {
			used = append(used, name)
		}
	}
	return hole, used, nil
}

// shiftTokens moves tokens lexed from an interpolation's own source to where
// that source sits in the file, starting at line:col (see StringPart.Col). Like
// upstream's expression scanner, it adds col to every token's column, including
// one on a later line of a multi-line expression. A zero line leaves the tokens
// where they are.
func shiftTokens(toks []token.Token, line, col int) {
	if line == 0 {
		return
	}
	shift := func(l, c *int) {
		*c += col - 1
		*l += line - 1
	}
	for i := range toks {
		shift(&toks[i].Line, &toks[i].Col)
		for j := range toks[i].Parts {
			if toks[i].Parts[j].IsExpr {
				shift(&toks[i].Parts[j].Line, &toks[i].Parts[j].Col)
			}
		}
	}
}

// parseFunExpr parses `fun(params) rettype { body }` as an expression.
func (p *parser) parseFunExpr() (*ast.FunExpr, error) {
	if err := p.enter("function"); err != nil {
		return nil, err
	}
	defer p.leave()
	t, _ := p.eat(token.Fun)
	// A lambda can declare type parameters too: `fun::<E, F>() > int => 12`.
	tps, err := p.typeParamList()
	if err != nil {
		return nil, err
	}
	fr, err := p.parseFunRest(false)
	if err != nil {
		return nil, err
	}
	return &ast.FunExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, TypeParams: tps, Params: fr.params, ParamAnnots: fr.paramAnnots, ParamDefaults: fr.paramDefaults, RetAnnot: fr.retAnnot, ErrAnnot: fr.errAnnot, YieldAnnot: fr.yieldAnnot, Body: fr.body}, nil
}

// funRest is the shared tail of a function: (params) rettype *> yieldtype { body }.
type funRest struct {
	params      []string
	paramAnnots []string // parallel to params
	// paramDefaults is parallel to params, with a nil entry for a parameter that
	// declares no `= expr` default.
	paramDefaults []ast.Node
	retAnnot      string
	errAnnot      string
	yieldAnnot    string
	body          *ast.BlockStmt
}

// parseFunRest parses the shared tail of a function: (params) rettype *> yieldtype { body }.
// With extern set the tail ends at a `;` instead of a body, and out.body stays nil.
func (p *parser) parseFunRest(extern bool) (funRest, error) {
	var out funRest
	if _, err := p.eat(token.LParen); err != nil {
		return funRest{}, err
	}
	for !p.check(token.RParen) && !p.check(token.EOF) {
		nameTok, err := p.eatBindingIdent()
		if err != nil {
			return funRest{}, err
		}
		out.params = append(out.params, nameTok.Val)
		// Strict parity with upstream Buzz: every parameter must be typed
		// (`name: type`), including `_` and lambda params.
		if !p.check(token.Colon) {
			return funRest{}, fmt.Errorf("buzz: line %d:%d: parameter %q must have a type annotation (name: type)", nameTok.Line, nameTok.Col, nameTok.Val)
		}
		p.advance()
		pa, err := p.readType()
		if err != nil {
			return funRest{}, err
		}
		out.paramAnnots = append(out.paramAnnots, pa)
		var def ast.Node
		if p.check(token.Assign) {
			p.advance()
			if def, err = p.parseExpr(); err != nil {
				return funRest{}, err
			}
		} else if strings.HasSuffix(pa, "?") {
			// A nullable parameter defaults to null, so a call may omit it: the
			// same rule that lets `final hello: int?;` bind without an initializer.
			def = &ast.NullLit{Pos: ast.Pos{Line: nameTok.Line, Col: nameTok.Col}}
		}
		out.paramDefaults = append(out.paramDefaults, def)
		if !p.check(token.Comma) {
			break
		}
		p.advance()
	}
	if _, err := p.eat(token.RParen); err != nil {
		return funRest{}, err
	}
	// Return type. With an explicit '>' arrow a return type is required, so a
	// leading '{' there unambiguously begins a map type (e.g. fun f() > {str:
	// str}) rather than the function body — isTypeStart deliberately omits '{'
	// for the arrowless case, where '{' is the body. Without '>', the type is
	// optional (a bare '{' is the body, meaning void).
	if p.check(token.Gt) {
		p.advance()
		if p.check(token.Void) {
			p.advance()
			out.retAnnot = "void"
		} else {
			rt, err := p.readType()
			if err != nil {
				return funRest{}, err
			}
			out.retAnnot = rt
		}
	} else if p.check(token.Void) || p.isTypeStart() {
		// Strict parity with upstream Buzz: a return type must be introduced by '>'.
		// `fun f() int {}` and `fun f() void {}` are rejected; write `fun f() > int {}`
		// or, for no return value, `fun f() {}` (implicit void).
		rt := p.peek()
		return funRest{}, fmt.Errorf("buzz: line %d:%d: return type must be preceded by '>' (write `> %s ...`)", rt.Line, rt.Col, rt.Val)
	}
	// !> error-set annotation: fun f() > T !> ErrType { }. Stored (not discarded)
	// so the checker can enforce propagate-or-catch: a function with a non-empty
	// errAnnot has declared it may raise, and a call to a raising function is
	// legal in its body without a surrounding try/catch. A bare `!>` with no
	// following type (permitted by the grammar below) still counts as a
	// declared raise, of an unnamed error set, recorded as "any" to match the
	// checker's existing convention for an untyped catch clause.
	// Consume optional *> yield-type annotation, BEFORE !>: upstream's order is
	// `> Ret *> Yield !> Err` (its own src/lib/sqlite.buzz:193 writes it that way) and
	// it rejects the reverse with "Expected `,` after error type", reading the `*>` as
	// a continuation of the error LIST. gopherbuzz parsed !> first, so the one form
	// upstream documents did not parse here at all and the only form that did was one
	// upstream refuses: a divergence in both directions at once. Nothing in this
	// workspace used the old order.
	//
	// A non-optional yield type is legal. Upstream required optional-or-void until
	// fb54e7b, which dropped the check and instead types `resume` as the yield type
	// made optional -- resume still answers null when the fiber returns without
	// yielding again. gopherbuzz needs no counterpart to that second half: this
	// checker does not model optionality at all (annotParser consumes a trailing `?`
	// and records nothing, and Null is assignable to every type), so `resume` was
	// already permissive in exactly that direction. The reject was all there was.
	if p.check(token.YieldArrow) {
		p.advance()
		if p.check(token.Void) {
			p.advance()
			out.yieldAnnot = "void"
		} else {
			ya, err := p.readType()
			if err != nil {
				return funRest{}, err
			}
			out.yieldAnnot = ya
		}
	}
	if p.check(token.ErrArrow) {
		p.advance()
		if p.isTypeStart() {
			ea, err := p.readType()
			if err != nil {
				return funRest{}, err
			}
			out.errAnnot = ea
			for p.check(token.Comma) {
				p.advance()
				if p.check(token.LBrace) || !p.isTypeStart() {
					break
				}
				next, err := p.readType()
				if err != nil {
					return funRest{}, err
				}
				out.errAnnot += "," + next
			}
		} else {
			out.errAnnot = "any"
		}
	}
	// An extern declaration stops here: the semicolon stands where a body would be,
	// and the implementation comes from the host rather than from this source.
	if extern {
		if _, err := p.eat(token.Semicolon); err != nil {
			return funRest{}, err
		}
		return out, nil
	}
	// Expression-body function: `fun f(x: int) > int => expr;` desugars to a
	// block that returns expr, matching upstream Buzz's arrow-body sugar. It
	// works with or without an explicit return type (upstream permits
	// `fun bright(text: str) => color(...)`, no `>` clause), so this check sits
	// after the optional return/error/yield annotations and before the block form.
	if p.check(token.FatArrow) {
		arrow := p.advance()
		pos := ast.Pos{Line: arrow.Line, Col: arrow.Col}
		// A `> void` arrow body is a statement position: its value is discarded,
		// and upstream writes an assignment there (`=> sum = sum + value`). An
		// assignment is not an expression in Buzz, so parseExpr would stop at the
		// target and choke on the `=`; parseAssignTail accepts both shapes and
		// already returns a statement node.
		var stmt ast.Node
		if out.retAnnot == "void" {
			s, err := p.parseAssignTail()
			if err != nil {
				return funRest{}, err
			}
			stmt = s
		} else {
			expr, err := p.parseExpr()
			if err != nil {
				return funRest{}, err
			}
			stmt = &ast.ReturnStmt{Pos: pos, Value: expr}
		}
		if p.check(token.Semicolon) {
			p.advance()
		}
		out.body = &ast.BlockStmt{Pos: pos, Stmts: []ast.Node{stmt}}
		return out, nil
	}
	body, err := p.parseBlock()
	if err != nil {
		return funRest{}, err
	}
	out.body = body
	return out, nil
}

// parseMapLit parses {"key": val, ...}; an empty {} is an empty map.
// maxTupleLen is upstream's cap on a tuple literal: `.{ 1, 2, 3, 4, 5 }` is a compile
// error there, and the `t.N` shorthand is defined only for N in 0..maxTupleLen-1.
const maxTupleLen = 4

// validTupleIndex reports whether raw is the source spelling of a tuple index: one of
// the plain decimal digits 0..3. It compares the RAW text rather than a parsed value
// because upstream rejects `0b10`, `0x10` and `0_0` as indexes even though each denotes
// an in-range number.
func validTupleIndex(raw string) bool {
	return len(raw) == 1 && raw[0] >= '0' && raw[0] < '0'+maxTupleLen
}

// parseAnonObjectLit parses `{ name = expr, ... }` (the brace of a `.{...}` literal)
// into a map keyed by the field names.
//
// It also parses upstream's TUPLE form, `.{ a, b }`, whose elements are positional.
// A tuple is not a distinct runtime type here: it is an anonymous object whose fields
// are named by their decimal index, which is the same thing upstream's `t.0` and
// `t.@"0"` accessors read. So both spellings land on the same map.
func (p *parser) parseAnonObjectLit() (*ast.MapExpr, error) {
	if err := p.enter("anonymous object"); err != nil {
		return nil, err
	}
	defer p.leave()
	t, err := p.eat(token.LBrace)
	if err != nil {
		return nil, err
	}
	m := &ast.MapExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}, Anon: true}
	for !p.check(token.RBrace) && !p.check(token.EOF) {
		// A named field is `ident = expr`, or the `{ ident }` shorthand for
		// `ident = ident` that parseFieldValue handles. Anything else is a positional
		// element. That is exactly why upstream's own test parenthesizes a bare
		// identifier to "force" a tuple: `.{ name }` is the shorthand, `.{ (name) }`
		// is a one-element tuple.
		named := false
		if p.check(token.Ident) {
			next := p.peekAt(1).Kind
			named = next == token.Assign || next == token.Comma || next == token.RBrace
		}
		if named {
			nameTok, err := p.eatIdent()
			if err != nil {
				return nil, err
			}
			val, err := p.parseFieldValue(nameTok)
			if err != nil {
				return nil, err
			}
			if m.Tuple {
				return nil, fmt.Errorf("buzz: line %d:%d: cannot mix tuple elements and named fields in one anonymous object", nameTok.Line, nameTok.Col)
			}
			m.Keys = append(m.Keys, &ast.StringLit{Pos: ast.Pos{Line: nameTok.Line, Col: nameTok.Col}, Val: nameTok.Val})
			m.Values = append(m.Values, val)
		} else {
			elem := p.peek()
			val, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			if len(m.Keys) > 0 && !m.Tuple {
				return nil, fmt.Errorf("buzz: line %d:%d: cannot mix tuple elements and named fields in one anonymous object", elem.Line, elem.Col)
			}
			if len(m.Keys) == maxTupleLen {
				return nil, fmt.Errorf("buzz: line %d:%d: a tuple cannot have more than %d elements", elem.Line, elem.Col, maxTupleLen)
			}
			m.Tuple = true
			m.Keys = append(m.Keys, &ast.StringLit{
				Pos: ast.Pos{Line: elem.Line, Col: elem.Col},
				Val: strconv.Itoa(len(m.Keys)),
			})
			m.Values = append(m.Values, val)
		}
		if !p.check(token.Comma) {
			break
		}
		p.advance()
	}
	if _, err := p.eat(token.RBrace); err != nil {
		return nil, err
	}
	return m, nil
}

func (p *parser) parseMapLit() (*ast.MapExpr, error) {
	if err := p.enter("map literal"); err != nil {
		return nil, err
	}
	defer p.leave()
	t, err := p.eat(token.LBrace)
	if err != nil {
		return nil, err
	}
	m := &ast.MapExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}}
	// Typed map literal `{<K: V>}`, and upstream's non-empty `{<K: V>, "k": v}` where
	// the types annotate the entries that follow. The types are a static hint (the VM
	// tracks them dynamically), but they are recorded rather than skipped because the
	// value type is what resolves an inferred enum case in a value position.
	if p.check(token.Lt) {
		inner, err := p.readGenericArg()
		if err != nil {
			return nil, err
		}
		// Split at the first colon OUTSIDE any bracket, so a composite key type such
		// as `<{int: str}: bool>` splits on its own colon rather than the nested one.
		depth, cut := 0, -1
		for i := 0; i < len(inner) && cut < 0; i++ {
			switch inner[i] {
			case '[', '{', '<', '(':
				depth++
			case ']', '}', '>', ')':
				depth--
			case ':':
				if depth == 0 {
					cut = i
				}
			}
		}
		if cut >= 0 {
			m.KeyType = strings.TrimSpace(inner[:cut])
			m.ValType = strings.TrimSpace(inner[cut+1:])
		}
		if !p.check(token.Comma) {
			if _, err := p.eat(token.RBrace); err != nil {
				return nil, err
			}
			return m, nil
		}
		p.advance() // ','
	}
	for !p.check(token.RBrace) && !p.check(token.EOF) {
		key, err := p.parseMapKey()
		if err != nil {
			return nil, err
		}
		if _, err := p.eat(token.Colon); err != nil {
			return nil, err
		}
		val, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		m.Keys = append(m.Keys, key)
		m.Values = append(m.Values, val)
		if !p.check(token.Comma) {
			break
		}
		p.advance()
	}
	if _, err := p.eat(token.RBrace); err != nil {
		return nil, err
	}
	return m, nil
}

// parseMapKey parses one map-literal key. It is a plain expression, matching
// upstream's `map` parser (`const key = try self.expression(false)`).
//
// A bare identifier used to be lifted to a string literal here, so `{ a: 1 }`
// meant `{ "a": 1 }`. That is not a superset but a silently different answer:
// upstream EVALUATES `a`, which is what lets a map be keyed by an object
// (`{ bandit: true }` in upstream's protocols.buzz). Nothing in this module or
// in the magus embedding wrote the lifted form, so it is gone rather than
// gated. `.{ a = 1 }` is the anonymous-object literal and still names fields
// with identifiers; see parseAnonObjectLit.
func (p *parser) parseMapKey() (ast.Node, error) {
	return p.parseExpr()
}

func (p *parser) parseListLit() (*ast.ListExpr, error) {
	if err := p.enter("list literal"); err != nil {
		return nil, err
	}
	defer p.leave()
	t, err := p.eat(token.LBracket)
	if err != nil {
		return nil, err
	}
	lst := &ast.ListExpr{Pos: ast.Pos{Line: t.Line, Col: t.Col}}
	// Typed empty-list literal `[<T>]` (upstream Buzz): capture the element type
	// so the checker can infer `[T]` rather than defaulting to `[any]`. The VM
	// tracks element types dynamically, but the static checker needs the hint to
	// type-check returns of accumulated lists.
	if p.check(token.Lt) {
		elem, err := p.readGenericArg()
		if err != nil {
			return nil, err
		}
		lst.ElemType = elem
		// `[<T>]` is the empty typed literal, but upstream also allows `[<T>, a, b]`,
		// where the type is still only an ANNOTATION and the elements follow it: in
		// `[<Locale>, .it]` the type is what lets `.it` resolve, and `list[0]` is `.it`,
		// not the type. Requiring `]` here rejected every non-empty form.
		if !p.check(token.Comma) {
			if _, err := p.eat(token.RBracket); err != nil {
				return nil, err
			}
			return lst, nil
		}
		p.advance() // ','
	}
	for !p.check(token.RBracket) && !p.check(token.EOF) {
		item, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		lst.Items = append(lst.Items, item)
		if !p.check(token.Comma) {
			break
		}
		p.advance()
	}
	if _, err := p.eat(token.RBracket); err != nil {
		return nil, err
	}
	return lst, nil
}

// qualifierText spells the namespace part of a qualified type name the way the
// source wrote it (`a\b` for `a\b\Name`), or "" when n is not a plain name chain.
func qualifierText(n ast.Node) string {
	switch v := n.(type) {
	case *ast.IdentExpr:
		return v.Name
	case *ast.MemberExpr:
		if outer := qualifierText(v.Object); outer != "" {
			return fmt.Sprintf(`%s\%s`, outer, v.Name)
		}
	}
	return ""
}

// parseObjectLit parses `Name{ field = val, ... }` given the already-parsed name.
func (p *parser) parseObjectLit(name *ast.IdentExpr) (*ast.ObjectLit, error) {
	return p.parseObjectLitNamed(name.Name)
}

// parseFieldValue parses the value of one object-literal field whose name token
// has already been consumed. `field = expr` is the full form; upstream also
// allows punning a same-named variable, so a field followed by `,` or `}`
// resolves to the identifier of the same name.
func (p *parser) parseFieldValue(nameTok token.Token) (ast.Node, error) {
	if p.check(token.Comma) || p.check(token.RBrace) {
		return &ast.IdentExpr{Pos: ast.Pos{Line: nameTok.Line, Col: nameTok.Col}, Name: nameTok.Val}, nil
	}
	if _, err := p.eat(token.Assign); err != nil {
		return nil, err
	}
	return p.parseExpr()
}

// parseObjectLitNamed parses `{ field = val, ... }` for an object whose type
// name is already known (a bare `Name` or the last segment of a qualified
// `ns\Name`).
func (p *parser) parseObjectLitNamed(typeName string) (*ast.ObjectLit, error) {
	if err := p.enter("object literal"); err != nil {
		return nil, err
	}
	defer p.leave()
	t, err := p.eat(token.LBrace)
	if err != nil {
		return nil, err
	}
	lit := &ast.ObjectLit{Pos: ast.Pos{Line: t.Line, Col: t.Col}, TypeName: typeName}
	for !p.check(token.RBrace) && !p.check(token.EOF) {
		fieldTok, err := p.eatIdent()
		if err != nil {
			return nil, err
		}
		val, err := p.parseFieldValue(fieldTok)
		if err != nil {
			return nil, err
		}
		lit.Keys = append(lit.Keys, fieldTok.Val)
		lit.Values = append(lit.Values, val)
		if !p.check(token.Comma) {
			break
		}
		p.advance()
	}
	if _, err := p.eat(token.RBrace); err != nil {
		return nil, err
	}
	return lit, nil
}

// isAssignable reports whether n is a valid assignment target.
func isAssignable(n ast.Node) bool {
	switch n.(type) {
	case *ast.IdentExpr, *ast.MemberExpr, *ast.IndexExpr:
		return true
	default:
		return false
	}
}
