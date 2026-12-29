package knowledge

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/token"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/types"
)

// buzzShardName is the singleton shard holding buzz-source nodes (files,
// functions, imports, rationale comments) across the whole workspace.
const buzzShardName = "@buzz"

// Keep the entry point on the file. The symbol index replaces function nodes.
const attrBuzzEntry = "buzz_entry"

// markerRe matches a rationale marker inside a comment block (the Graphify idea
// worth copying: NOTE/WHY/HACK/TODO comments carry the "why" a reader most wants).
// It runs over the lexer's already-stripped comment text (no leading "//"), so a
// "//" inside a string literal can never false-match.
var markerRe = regexp.MustCompile(`^\s*(NOTE|WHY|HACK|TODO|FIXME|XXX)\b:?\s*(.*)`)

// fnLine is a top-level function's name and declaration line, used to bind a
// rationale comment to the function that encloses it.
type fnLine struct {
	name string
	line int
}

// assembleBuzz walks every .buzz source file under root and extracts: a file node
// per file, a function node per declaration (file contains function), intra-file
// call edges (function calls function), import edges (resolved to a file where
// possible, else an inferred edge to the literal), and rationale nodes tied to
// their enclosing function. Deterministic and LLM-free.
func assembleBuzz(root string) Shard { return assembleBuzzIn(WalkTree(root)) }

// assembleBuzzIn is assembleBuzz over a walk already taken.
func assembleBuzzIn(w *TreeWalk) Shard {
	root := w.root
	s := Shard{Name: buzzShardName}
	files := w.buzzFiles()
	scanned := make(map[string]bool, len(files))
	for _, f := range files {
		scanned[f] = true
	}
	diagrams := &diagramExtractor{scanned: scanned, byID: map[string]int{}}

	for _, rel := range files {
		src, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			continue
		}
		content := string(src)
		fID := fileID(rel)
		// The language attr gives buzz file nodes parity with the SCIP file nodes, so
		// `language:` groups every source file the same way regardless of how it was
		// extracted (magus's own AST walk here, a foreign indexer there).
		attrs := fileSizeAttrs(map[string]string{"language": "buzz"}, types.CountLines(src), len(src))
		s.Nodes = append(s.Nodes, types.KnowledgeNode{ID: fID, Kind: types.KindFile, Label: rel, Source: rel, Attrs: attrs})

		prog, err := buzz.ParseEmbedded(content)
		if err != nil || prog == nil {
			continue
		}

		// Top-level function names (for intra-file call resolution) and their lines
		// (for binding rationale comments to the enclosing function).
		sameFile := map[string]bool{}
		diagramNS, magusNS, drawsDiagrams := diagramNamespaces(prog)
		var consts map[string]string
		if drawsDiagrams {
			consts = stringConsts(prog)
		}
		var fnLines []fnLine
		for _, stmt := range prog.Stmts {
			if expr, ok := stmt.(*ast.ExprStmt); ok && magusNS != "" {
				if _, name, called := namespaceCall(expr.Expr, magusNS); called && name == "project" {
					attrs[attrBuzzEntry] = "project"
				}
			}
			if d, ok := stmt.(*ast.FunDecl); ok {
				if d.Name == "main" && !d.IsExtern {
					attrs[attrBuzzEntry] = "main"
				}
				sameFile[d.Name] = true
				fnLines = append(fnLines, fnLine{d.Name, d.Line})
			}
		}

		for _, stmt := range prog.Stmts {
			switch d := stmt.(type) {
			case *ast.FunDecl:
				fnID := functionID(rel, d.Name)
				attrs := map[string]string{}
				if d.IsExported {
					attrs["exported"] = "true"
				}
				s.Nodes = append(s.Nodes, types.KnowledgeNode{
					ID: fnID, Kind: types.KindFunction, Label: d.Name, Doc: d.Doc,
					Source: fmt.Sprintf("%s:%s", rel, strconv.Itoa(d.Line)), Attrs: nilIfEmpty(attrs),
				})
				s.Edges = append(s.Edges, extractedEdge(fID, fnID, types.RelationContains, rel))
				s.Edges = append(s.Edges, callEdges(rel, d, sameFile)...)
				if drawsDiagrams {
					diagrams.appendDiagrams(&s, rel, d, diagramNS, magusNS, consts)
				}
			case *ast.ImportStmt:
				if target, ok := resolveBuzzImport(d.Path, scanned); ok {
					s.Edges = append(s.Edges, extractedEdge(fID, fileID(target), types.RelationImports, rel))
				} else {
					iID := fmt.Sprintf("%s:%s", types.KindImport, d.Path)
					n := types.KnowledgeNode{ID: iID, Kind: types.KindImport, Label: d.Path}
					// A dangling workspace-relative import is an extraction ambiguity
					// (MGS7001); a compiled-in module (magus/*, buzz stdlib) or a remote
					// spell is expected to be unresolvable and stays untagged.
					if !isBuiltinImport(d.Path) && !spell.IsRemoteImport(d.Path) {
						n.Diagnostics = []types.DiagnosticCode{types.UnresolvableBuzzImport}
					}
					s.Nodes = append(s.Nodes, n)
					s.Edges = append(s.Edges, inferredEdge(fID, iID, types.RelationImports, rel, 0.7))
				}
			}
		}

		s.Nodes, s.Edges = appendRationale(s.Nodes, s.Edges, rel, content, fnLines)
	}
	return s
}

// appendRationale reuses the Buzz lexer (token.Tokenize) rather than re-scanning
// raw lines: every non-trailing comment block is attached to the next token's Doc
// (already "//"-stripped), so markers inside a string literal never match, and a
// marker is bound to the code it precedes (the token's line), which is the
// function it documents. One rationale node per marker line, tied rationale_for to
// the enclosing function.
func appendRationale(nodes []types.KnowledgeNode, edges []types.KnowledgeEdge, rel, content string, fnLines []fnLine) ([]types.KnowledgeNode, []types.KnowledgeEdge) {
	toks, err := token.Tokenize(content)
	if err != nil {
		return nodes, edges
	}
	seen := map[string]bool{}
	for _, tk := range toks {
		if tk.Doc == "" {
			continue
		}
		for _, dl := range strings.Split(tk.Doc, "\n") {
			m := markerRe.FindStringSubmatch(dl)
			if m == nil {
				continue
			}
			prov := fmt.Sprintf("%s:%s", rel, strconv.Itoa(tk.Line))
			rID := fmt.Sprintf("%s:%s", fmt.Sprintf("%s:%s:%s", types.KindRationale, rel, strconv.Itoa(tk.Line)), m[1])
			if seen[rID] {
				continue
			}
			seen[rID] = true
			nodes = append(nodes, types.KnowledgeNode{
				ID: rID, Kind: types.KindRationale, Label: m[1], Doc: strings.TrimSpace(m[2]), Source: prov,
			})
			// Link the rationale to its enclosing function, or (for a file-scope comment sitting above the
			// first declaration) to the FILE it annotates. Without this fallback a file-level WHY/NOTE
			// produced a 0-degree orphan node (a known isolated-node source); every rationale now has a home.
			if fn := enclosingFunction(fnLines, tk.Line); fn != "" {
				edges = append(edges, extractedEdge(rID, functionID(rel, fn), types.RelationRationaleFor, prov))
			} else {
				edges = append(edges, extractedEdge(rID, fileID(rel), types.RelationRationaleFor, prov))
			}
		}
	}
	return nodes, edges
}

// callEdges returns the intra-file function->function call edges for one function:
// bare calls (IdentExpr callee) to another function defined in the same file,
// deduped, excluding self-recursion. Uses ast.Inspect for full AST coverage
// so a call nested in an if-condition or loop body is not missed.
func callEdges(rel string, d *ast.FunDecl, sameFile map[string]bool) []types.KnowledgeEdge {
	// An extern fun has no body to call from.
	if d.Body == nil {
		return nil
	}
	fnID := functionID(rel, d.Name)
	seen := map[string]bool{}
	var out []types.KnowledgeEdge
	ast.Inspect(d.Body, func(n ast.Node) bool {
		ce, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		id, ok := ce.Callee.(*ast.IdentExpr)
		if ok && sameFile[id.Name] && id.Name != d.Name && !seen[id.Name] {
			seen[id.Name] = true
			out = append(out, extractedEdge(fnID, functionID(rel, id.Name), types.RelationCalls, rel))
		}
		return true
	})
	return out
}

// enclosingFunction returns the name of the function whose declaration line is the
// greatest <= line (i.e. the function the comment sits inside), or "" when the
// comment precedes the first function.
func enclosingFunction(fnLines []fnLine, line int) string {
	name := ""
	best := -1
	for _, f := range fnLines {
		if f.line <= line && f.line > best {
			best, name = f.line, f.name
		}
	}
	return name
}

// buzzStdlibModules are the bare-name imports gopherbuzz registers as its
// standard library (mirrors gopherbuzz/std Modules). An unresolved import of one
// is a compiled-in module, not a dangling workspace file, so it is not flagged
// MGS7001. Kept as a small static set rather than wired to the gopherbuzz
// registry: the upstream stdlib is stable, and a new module is a rare,
// deliberate event. magus's own stdlib is the "magus"/"magus/*" namespace.
var buzzStdlibModules = map[string]bool{
	"std": true, "math": true, "fs": true, "os": true, "crypto": true,
	"gc": true, "debug": true, "io": true, "serialize": true, "buffer": true,
	"ffi": true, "assertcore": true, "assert": true, "suite": true, "testing": true,
}

// isBuiltinImport reports whether path names a compiled-in module (magus stdlib
// or a buzz stdlib module) rather than a workspace .buzz file. The upstream
// `buzz:` package-scheme prefix is stripped first, so `import "buzz:os"` is the
// stdlib os, same as a bare `import "os"`.
func isBuiltinImport(path string) bool {
	path = strings.TrimPrefix(path, "buzz:")
	if path == "magus" || strings.HasPrefix(path, "magus/") {
		return true
	}
	return buzzStdlibModules[path]
}

// resolveBuzzImport best-effort maps an import path to a scanned .buzz file (rel to
// root). It is a graph-linking heuristic, not an authoritative reimplementation of
// Buzz's resolver: candidates cover the file (<path>.buzz) and directory-module
// (<path>/spell.buzz) forms, resolved root-relative (matching upstream's CWD-
// relative resolution; see the upstream-buzz-import-resolution memory). Built-in
// magus/* imports and anything not matching a scanned file stay unresolved (the
// caller records the literal as an inferred edge).
func resolveBuzzImport(path string, scanned map[string]bool) (string, bool) {
	for _, c := range []string{path + ".buzz", path + "/spell.buzz", path} {
		if strings.HasSuffix(c, ".buzz") && scanned[filepath.ToSlash(filepath.Clean(c))] {
			return filepath.ToSlash(filepath.Clean(c)), true
		}
	}
	return "", false
}

func (w *TreeWalk) buzzFiles() []string {
	return w.scan(walkBuzz, func(f treeFile) bool { return strings.HasSuffix(f.rel, ".buzz") })
}
