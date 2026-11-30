package testpairing

import (
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/tools/go/analysis"
)

const pairingDoc = `check that every test file pairs with a source file of the same name

X_test.go accompanies X.go. It also pairs when X less its build suffixes names a
source file (rawconn_linux_test.go and rawconn.go), or when X names a platform
family (tree_test.go and tree_linux.go with no tree.go). An external test package
holding only godoc examples pairs with its package, whatever its name: godoc shows
an example on the package or the identifier it names, never beside a file, and no
in-package _test.go can take it. Nothing else pairs: not a conventional name such
as example_test.go or main_test.go, not a benchmark file, not a marker comment, and
there is no allow list.

When some prefix of X names a source file - resolver_edge_cases_test.go against
resolver.go - the message says which file's tests these are.

It also holds integration tests to their tag: a test named TestIntegration* sits
in a file behind //go:build integration, that file declares no other top-level
test, and it pairs through an _integration segment (claim_integration_test.go
with claim.go).`

// Pairing reports a test file with no source file of the same stem. It has no
// options and reports under the name testpair rather than testpairing, so the one
// directive a tree legitimately writes, //nolint:testpairing for an external test
// package that dodges an import cycle, does not silence it.
var Pairing = &analysis.Analyzer{Name: "testpair", Doc: pairingDoc, Run: runPairing}

// benchmarkNames are the conventional names for a file of benchmarks kept apart
// from the tests of what they measure. They pair like any other name; matching
// them only picks the message.
var benchmarkNames = []string{
	"bench_test.go", "*_bench_test.go",
	"benchmark_test.go", "*_benchmark_test.go",
}

func runPairing(pass *analysis.Pass) (any, error) {
	// A Go package is one directory, so in practice this holds a single entry.
	// Keying by directory rather than reading once per pass avoids assuming that
	// of a driver that positions a file elsewhere.
	listings := map[string]map[string]bool{}
	loaded := map[*ast.File]bool{}

	for _, f := range pass.Files {
		loaded[f] = true
	}

	for path, f := range goFiles(pass) {
		name := filepath.Base(path)
		if !strings.HasSuffix(name, "_test.go") {
			continue
		}

		// goFiles parses an ignored file through its package clause only, and the
		// naming rule needs its constraint and its functions.
		whole := f
		if !loaded[f] {
			whole = parseWhole(pass, path)
		}

		tagged := whole != nil && behindIntegrationTag(whole)
		if whole != nil {
			for _, d := range integrationNaming(whole, tagged) {
				pass.Report(d)
			}
		}

		if documentsThePackage(f) {
			continue
		}

		dir := filepath.Dir(path)

		sources, ok := listings[dir]
		if !ok {
			sources = sourceNames(dir)
			listings[dir] = sources
		}

		if message := pairing(name, sources, tagged); message != "" {
			pass.Report(analysis.Diagnostic{Pos: f.Package, Message: message})
		}
	}

	return nil, nil
}

// pairing returns the diagnostic for the test file name, or "" when it pairs.
// A file behind the integration tag may add an _integration segment, so
// claim_integration_test.go pairs with claim.go as claim_test.go does.
func pairing(name string, sources map[string]bool, tagged bool) string {
	base := strings.TrimSuffix(name, "_test.go")

	// Exact pair first. Trimming ahead of this lookup hides a source file carrying
	// the same suffix (cipher_gcm_arm64_test.go beside cipher_gcm_arm64.go), and
	// the trimmed name then reaches the narrowing search and matches some shorter
	// name. The crypto packages are full of that shape.
	if sources[base] {
		return ""
	}

	// Then the pair a build suffix hides: rawconn_linux_test.go covers the linux
	// build of rawconn.go. That is a constraint, not a narrowing.
	trimmed := trimBuildSuffixes(base)
	if tagged {
		trimmed = trimBuildSuffixes(strings.TrimSuffix(trimmed, "_"+integrationTag))
	}

	if sources[trimmed] {
		return ""
	}

	// Narrowing before the family: a family is not a file the tests could have been
	// added to, and a named owner is the more useful message.
	if owner := nearestSource(trimmed, sources); owner != "" {
		return fmt.Sprintf("%s narrows %s.go; these tests belong in %s_test.go", name, owner, owner)
	}

	if pairsWithFamily(trimmed, sources) {
		return ""
	}

	if matchesAny(benchmarkNames, name) {
		return fmt.Sprintf("%s keeps benchmarks apart from the tests of the file they measure; "+
			"move them into that file's _test.go", name)
	}

	return fmt.Sprintf("%s has no source file of the same name; move its tests into the _test.go "+
		"of the file they exercise, or move the code it owns into %s.go", name, base)
}

// documentsThePackage reports whether f is an external test package declaring
// Example functions and no Test, Benchmark or Fuzz. No file of the package
// can hold it, since a file declares one package.
func documentsThePackage(f *ast.File) bool {
	if !strings.HasSuffix(f.Name.Name, "_test") {
		return false
	}

	examples := false

	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}

		switch name := fn.Name.Name; {
		case goTestName(name, "Example"):
			examples = true
		case goTestName(name, "Test"), goTestName(name, "Benchmark"), goTestName(name, "Fuzz"):
			return false
		}
	}

	return examples
}

// goTestName reports whether go test reads name as a function of kind prefix:
// the prefix alone, or followed by anything but a lowercase letter.
func goTestName(name, prefix string) bool {
	rest, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return false
	}

	r, _ := utf8.DecodeRuneInString(rest)

	return rest == "" || !unicode.IsLower(r)
}

// pairsWithFamily reports whether some source file is base plus build suffixes only,
// so tree_test.go pairs with tree_linux.go.
func pairsWithFamily(base string, sources map[string]bool) bool {
	for source := range sources {
		if source != base && trimBuildSuffixes(source) == base {
			return true
		}
	}

	return false
}

func matchesAny(patterns []string, name string) bool {
	return slices.ContainsFunc(patterns, func(pattern string) bool {
		ok, _ := filepath.Match(pattern, name)
		return ok
	})
}

// sourceNames returns the base names of dir's non-test Go files with the .go
// suffix trimmed, so resolver.go yields "resolver". An unreadable directory
// yields no names: a cgo or overlay path outside the module, or a directory
// removed between package load and analysis, is reported as unpaired rather than
// failing the whole run.
//
// The listing comes off disk rather than out of the pass because the pass does
// not always hold the answer: an external test package is loaded with none of
// the package's source files, and a source file a build constraint excludes is
// in no pass on this platform yet still pairs.
func sourceNames(dir string) map[string]bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}

	names := make(map[string]bool, len(entries))

	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}

		names[strings.TrimSuffix(name, ".go")] = true
	}

	return names
}

// integrationTag keeps a file out of the default test run.
const integrationTag = "integration"

// parseWhole parses path with its comments, or returns nil when it cannot be
// read or parsed, as goFiles skips such a file.
func parseWhole(pass *analysis.Pass, path string) *ast.File {
	read := pass.ReadFile
	if read == nil {
		read = os.ReadFile
	}

	content, err := read(path)
	if err != nil {
		return nil
	}

	f, err := parser.ParseFile(pass.Fset, path, content, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil
	}

	return f
}

// behindIntegrationTag reports whether f's //go:build expression can match and
// every match requires integration.
func behindIntegrationTag(f *ast.File) bool {
	for _, group := range f.Comments {
		if group.Pos() >= f.Package {
			break
		}

		for _, c := range group.List {
			if !constraint.IsGoBuild(c.Text) {
				continue
			}

			if !strings.Contains(c.Text, integrationTag) {
				return false
			}

			expr, err := constraint.Parse(c.Text)
			if err != nil {
				return false
			}

			tags := make(map[string]bool)
			// Eval visits every tag, including those in branches that cannot match.
			expr.Eval(func(tag string) bool {
				tags[tag] = false
				return false
			})
			if _, mentionsIntegration := tags[integrationTag]; !mentionsIntegration {
				return false
			}

			delete(tags, integrationTag)
			var otherTags []string
			for tag := range tags {
				otherTags = append(otherTags, tag)
			}
			slices.Sort(otherTags)
			clear(tags)
			tags[integrationTag] = false
			if buildConstraintCanMatch(expr, tags, otherTags) {
				return false
			}

			tags[integrationTag] = true
			return buildConstraintCanMatch(expr, tags, otherTags)
		}
	}

	return false
}

// Repeated references to a tag share its assignment throughout the search.
func buildConstraintCanMatch(expr constraint.Expr, tags map[string]bool, remaining []string) bool {
	canMatch, canMiss := buildConstraintBounds(expr, tags)
	if !canMatch || !canMiss {
		return canMatch
	}

	tag := remaining[0]
	defer delete(tags, tag)
	tags[tag] = false
	if buildConstraintCanMatch(expr, tags, remaining[1:]) {
		return true
	}

	tags[tag] = true
	return buildConstraintCanMatch(expr, tags, remaining[1:])
}

// An unassigned tag can take either value. The bounds may overestimate the
// possibilities until the same tag gets a value at every occurrence.
func buildConstraintBounds(expr constraint.Expr, tags map[string]bool) (canMatch, canMiss bool) {
	switch x := expr.(type) {
	case *constraint.TagExpr:
		value, assigned := tags[x.Tag]
		return value || !assigned, !value || !assigned
	case *constraint.NotExpr:
		matches, misses := buildConstraintBounds(x.X, tags)
		return misses, matches
	case *constraint.AndExpr:
		leftMatches, leftMisses := buildConstraintBounds(x.X, tags)
		rightMatches, rightMisses := buildConstraintBounds(x.Y, tags)
		return leftMatches && rightMatches, leftMisses || rightMisses
	case *constraint.OrExpr:
		leftMatches, leftMisses := buildConstraintBounds(x.X, tags)
		rightMatches, rightMisses := buildConstraintBounds(x.Y, tags)
		return leftMatches || rightMatches, leftMisses && rightMisses
	default:
		panic("unexpected build constraint expression")
	}
}

// integrationNaming reports a TestIntegration* function or method outside the
// tag, and any other top-level test behind it. A suite's methods run under its
// top-level function, so a tagged file leaves their names free.
func integrationNaming(f *ast.File, tagged bool) []analysis.Diagnostic {
	var found []analysis.Diagnostic

	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}

		name := fn.Name.Name
		if !goTestName(name, "Test") || name == "TestMain" {
			continue
		}

		switch integration := goTestName(name, "TestIntegration"); {
		case integration && !tagged:
			found = append(found, analysis.Diagnostic{Pos: fn.Name.Pos(), Message: fmt.Sprintf(
				"%s is named as an integration test, so it runs only behind //go:build %s; "+
					"move it into a file carrying the tag, X_%s_test.go beside X_test.go",
				name, integrationTag, integrationTag)})
		case !integration && tagged && fn.Recv == nil:
			found = append(found, analysis.Diagnostic{Pos: fn.Name.Pos(), Message: fmt.Sprintf(
				"%s sits behind //go:build %s, which holds only TestIntegration* tests; "+
					"name it TestIntegration%s or move it into a file without the tag",
				name, integrationTag, strings.TrimPrefix(name, "Test"))})
		}
	}

	return found
}

// nearestSource trims trailing underscore-separated segments off base and returns
// the longest remaining prefix that names a source file, or "" when none does.
func nearestSource(base string, sources map[string]bool) string {
	for {
		i := strings.LastIndex(base, "_")
		if i < 0 {
			return ""
		}

		base = base[:i]
		if sources[base] {
			return base
		}
	}
}
