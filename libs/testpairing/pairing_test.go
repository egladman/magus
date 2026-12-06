package testpairing

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

// TestPairing runs testpair over a package holding every shape the rule decides:
// exact pairs, a build-suffix pair, a platform family, a source file carrying the
// same suffix as its test, narrowings, a benchmark file, and the conventional
// names the standard library exempts, which pair here like any other.
//
// concurrency_test.go is an external test package, so its pass holds no source
// files and the rule only reaches the right answer because the sibling listing is
// read off disk.
func TestPairing(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), Pairing, "pairing")
}

// TestPairingIgnoredFiles checks the files a build constraint keeps out of every
// pass on this platform: an unpaired one is still reported, at its package clause,
// and a paired one is not.
//
// analysistest reads `// want` only from loaded files, so this asserts on the
// diagnostics it returns and discards the "unexpected diagnostic" errors those
// produce.
func TestIgnoredFiles(t *testing.T) {
	results := analysistest.Run(discard{}, analysistest.TestData(), Pairing, "tagged")

	var reported []string

	for _, r := range results {
		for _, d := range r.Diagnostics {
			posn := r.Pass.Fset.Position(d.Pos)
			reported = append(reported, fmt.Sprintf("%s:%d", filepath.Base(posn.Filename), posn.Line))

			if !strings.HasPrefix(d.Message, "orphan_test.go has no source file of the same name") {
				t.Errorf("unexpected message: %s", d.Message)
			}
		}
	}

	slices.Sort(reported)
	reported = slices.Compact(reported)

	if want := []string{"orphan_test.go:3"}; !slices.Equal(reported, want) {
		t.Errorf("reported %v, want %v", reported, want)
	}
}

type discard struct{}

func (discard) Errorf(string, ...any) {}

// TestPairingMessages pins the decision for each name against a fixed listing,
// including the order the checks run in.
func TestMessages(t *testing.T) {
	sources := map[string]bool{
		"resolver":              true,
		"resolver_cache_purego": true,
		"bytes":                 true,
		"tree_linux":            true,
		"tree_darwin":           true,
		"relay_unix":            true,
		"widget":                true,
	}

	cases := []struct {
		name string
		want string
	}{
		{"resolver_test.go", ""},
		// Two build suffixes in a row, so trimming has to loop.
		{"bytes_js_wasm_test.go", ""},
		// The exact pair wins before trimming; trimmed first, it would narrow resolver.go.
		{"resolver_cache_purego_test.go", ""},
		{"tree_test.go", ""},
		{"relay_unix_test.go", ""},
		{"resolver_edge_cases_test.go", "resolver_edge_cases_test.go narrows resolver.go; these tests belong in resolver_test.go"},
		// nearestSource iterates twice: neither widget_cache_entry nor widget_cache is a source.
		{"widget_cache_entry_test.go", "widget_cache_entry_test.go narrows widget.go"},
		{"resolver_bench_test.go", "resolver_bench_test.go narrows resolver.go"},
		{"bench_test.go", "bench_test.go keeps benchmarks apart from the tests of the file they measure"},
		{"sweep_bench_test.go", "sweep_bench_test.go keeps benchmarks apart"},
		{"example_test.go", "example_test.go has no source file of the same name; move its tests into the _test.go of the file they exercise, or move the code it owns into example.go"},
		{"export_test.go", "export_test.go has no source file of the same name"},
		{"main_test.go", "main_test.go has no source file of the same name"},
		{"fuzz_test.go", "fuzz_test.go has no source file of the same name"},
		{"internal_test.go", "internal_test.go has no source file of the same name"},
		{"concurrency_test.go", "concurrency_test.go has no source file of the same name"},
		// The whole stem is a build suffix: nothing pairs and nothing narrows.
		{"unix_test.go", "unix_test.go has no source file of the same name"},
	}

	for _, tc := range cases {
		got := pairing(tc.name, sources, "")
		if tc.want == "" && got != "" {
			t.Errorf("pairing(%q) = %q, want it to pair", tc.name, got)
		}

		if tc.want != "" && !strings.HasPrefix(got, tc.want) {
			t.Errorf("pairing(%q) = %q, want prefix %q", tc.name, got, tc.want)
		}
	}
}

// TestPairingUnreadableDirectory pins that a directory the analyzer cannot list
// reports every test file as unpaired rather than failing or staying silent.
func TestUnreadableDirectory(t *testing.T) {
	sources := sourceNames(filepath.Join(t.TempDir(), "absent"))
	if got := pairing("widget_test.go", sources, ""); !strings.HasPrefix(got, "widget_test.go has no source file") {
		t.Errorf("pairing over an unreadable directory = %q", got)
	}
}

func parseTestFile(t *testing.T, src string) *ast.File {
	t.Helper()

	f, err := parser.ParseFile(token.NewFileSet(), "example_test.go", src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}

	return f
}

func TestExternalExamplesDocumentThePackage(t *testing.T) {
	f := parseTestFile(t, "package widget_test\n\nfunc helper() {}\n\nfunc Example_open() {}\n\nfunc ExampleWidget_Close() {}\n")
	if !documentsThePackage(f) {
		t.Error("an external file of examples and helpers should pair with its package")
	}
}

func TestExternalExamplesBesideATestDoNotPair(t *testing.T) {
	f := parseTestFile(t, "package widget_test\n\nimport \"testing\"\n\nfunc Example() {}\n\nfunc TestOpen(t *testing.T) {}\n")
	if documentsThePackage(f) {
		t.Error("a Test beside the examples tests some file, so the file should not pair")
	}
}

func TestInPackageExamplesDoNotDocumentThePackage(t *testing.T) {
	f := parseTestFile(t, "package widget\n\nfunc Example() {}\n")
	if documentsThePackage(f) {
		t.Error("an in-package example can join its file's _test.go, so it should not pair")
	}
}

func TestALowercaseSuffixIsNotAnExample(t *testing.T) {
	f := parseTestFile(t, "package widget_test\n\nfunc Exampled() {}\n")
	if documentsThePackage(f) {
		t.Error("go test does not run Exampled, so it should not pair")
	}
}

func TestATaggedIntegrationFilePairsWithItsSource(t *testing.T) {
	sources := map[string]bool{"claim": true}
	if got := pairing("claim_integration_test.go", sources, "integration"); got != "" {
		t.Errorf("a tagged claim_integration_test.go should pair with claim.go, got %q", got)
	}
}

func TestAnUntaggedIntegrationFileNarrows(t *testing.T) {
	sources := map[string]bool{"claim": true}
	if got := pairing("claim_integration_test.go", sources, ""); !strings.HasPrefix(got, "claim_integration_test.go narrows claim.go") {
		t.Errorf("an untagged claim_integration_test.go should narrow claim.go, got %q", got)
	}
}

func TestATaggedFileOnAPlatformPairs(t *testing.T) {
	sources := map[string]bool{"rawconn": true}
	if got := pairing("rawconn_integration_linux_test.go", sources, "integration"); got != "" {
		t.Errorf("a tagged linux integration file should pair with rawconn.go, got %q", got)
	}
}

func TestTheIntegrationTagAloneCounts(t *testing.T) {
	if !behindTag("integration", parseTestFile(t, "//go:build integration\n\npackage widget\n")) {
		t.Error("a file behind the integration tag should count")
	}
}

func TestTheIntegrationTagBesidePlatformCounts(t *testing.T) {
	if !behindTag("integration", parseTestFile(t, "//go:build linux && integration\n\npackage widget\n")) {
		t.Error("a linux build of the integration tag should count")
	}
}

func TestANegatedPlatformIsNotTheIntegrationTag(t *testing.T) {
	if behindTag("integration", parseTestFile(t, "//go:build !windows\n\npackage widget\n")) {
		t.Error("a file every non-windows build compiles should not count")
	}
}

func TestEitherTagIsNotTheIntegrationTag(t *testing.T) {
	if behindTag("integration", parseTestFile(t, "//go:build integration || e2e\n\npackage widget\n")) {
		t.Error("a file the e2e tag also compiles should not count")
	}
}

func TestAnUntaggedFileIsNotBehindTheTag(t *testing.T) {
	if behindTag("integration", parseTestFile(t, "// Package widget.\npackage widget\n")) {
		t.Error("a file with no constraint should not count")
	}
}

func TestMixedIntegrationTagConstraints(t *testing.T) {
	for _, tc := range []struct {
		constraint string
		want       bool
	}{
		{"(amd64 || arm64) && !buzz_safe && !buzz_unsafe", false},
		{"integration && (amd64 || arm64) && !buzz_safe", true},
		{"integration || (amd64 && !buzz_safe)", false},
		{"(integration || debug) && !debug", true},
		{"linux && (!integration || debug)", false},
		{"integration && debug && !debug", false},
	} {
		t.Run(tc.constraint, func(t *testing.T) {
			f := parseTestFile(t, "//go:build "+tc.constraint+"\n\npackage widget\n")
			if got := behindTag("integration", f); got != tc.want {
				t.Errorf("behindTag = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestATaggedE2EFilePairsWithItsSource(t *testing.T) {
	sources := map[string]bool{"session": true}
	if got := pairing("session_e2e_test.go", sources, "e2e"); got != "" {
		t.Errorf("a tagged session_e2e_test.go should pair with session.go, got %q", got)
	}
}

func TestAnotherKindsSegmentNarrows(t *testing.T) {
	sources := map[string]bool{"session": true}
	if got := pairing("session_e2e_test.go", sources, "integration"); !strings.HasPrefix(got, "session_e2e_test.go narrows session.go") {
		t.Errorf("an e2e segment behind the integration tag should narrow session.go, got %q", got)
	}
}

func TestAFilesKindIsTheTagItRequires(t *testing.T) {
	if got := testKind(parseTestFile(t, "//go:build e2e\n\npackage widget\n")); got != "e2e" {
		t.Errorf("testKind = %q, want e2e", got)
	}
}

func TestAFileEitherTagCompilesHasNoKind(t *testing.T) {
	if got := testKind(parseTestFile(t, "//go:build integration || e2e\n\npackage widget\n")); got != "" {
		t.Errorf("testKind = %q, want none", got)
	}
}

func TestAnUntaggedFileHasNoKind(t *testing.T) {
	if got := testKind(parseTestFile(t, "package widget\n")); got != "" {
		t.Errorf("testKind = %q, want none", got)
	}
}
