package filenames

import (
	"fmt"
	"strings"
	"testing"

	"github.com/egladman/magus/libs/conventions/internal/sourcetest"

	"golang.org/x/tools/go/analysis/analysistest"
)

// TestAnalyzer builds the vocabulary from a module on disk and checks the
// testdata against it. gate is known only from gate_linux.go, so suffixes are
// stripped on both sides; app/gen is skipped by directory. The pushgate package
// holds pushgate.go and its external test, which carry the package's own name
// and pass where the same names in app fire.
func TestAnalyzer(t *testing.T) {
	testdata := analysistest.TestData()
	sourcetest.Module(t, "example.com/m", "push/push.go", "gate/gate_linux.go", "time/time.go", "gen/gen.go")
	analyzer, err := New(Options{
		Module:   "example.com/m",
		SkipDirs: []string{"gen"},
		Suffixes: []string{"test", "linux"},
	})
	if err != nil {
		t.Fatal(err)
	}
	analysistest.Run(t, testdata, analyzer, "app", "app/gen", "pushgate")
}

// TestAllowKeepsAWordWhole pins identity as one word in a tree that also holds
// id.go and entity.go. The split alone cannot tell it from a mash, so without the
// allow entry the same file reports.
func TestAllowKeepsAWordWhole(t *testing.T) {
	testdata := analysistest.TestData()
	sourcetest.Module(t, "example.com/m", "id/id.go", "entity/entity.go")
	allowed, err := New(Options{Module: "example.com/m", Allow: []string{"identity"}})
	if err != nil {
		t.Fatal(err)
	}
	analysistest.Run(t, testdata, allowed, "word")
	unlisted, err := New(Options{Module: "example.com/m"})
	if err != nil {
		t.Fatal(err)
	}
	analysistest.Run(t, testdata, unlisted, "mash")
}

// TestNewChecksSkipDirs fails at construction on a skip entry naming no
// directory that holds Go files: the tree moved and the setting skips nothing.
// A directory the go tool never reads does not count.
func TestNewChecksSkipDirs(t *testing.T) {
	sourcetest.Module(t, "example.com/m", "push/push.go", "gen/gen.go", ".cache/x.go")
	for _, dir := range []string{"vendor", ".cache"} {
		_, err := New(Options{Module: "example.com/m", SkipDirs: []string{"gen", dir}})
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf(`filenames: skip-dirs entry "%s"`, dir)) {
			t.Errorf("%s: want an error naming the dead entry, got %v", dir, err)
		}
	}
}

// golangci-lint keys a package's cached findings on the analyzer name alone, so
// the name must change with the vocabulary or a rename elsewhere leaves a stale
// finding.
func TestAnalyzerNameFollowsVocabulary(t *testing.T) {
	name := func(files ...string) string {
		sourcetest.Module(t, "example.com/m", files...)
		analyzer, err := New(Options{Module: "example.com/m"})
		if err != nil {
			t.Fatal(err)
		}
		return analyzer.Name
	}
	both := name("push/push.go", "gate/gate.go", "app/pushgate.go")
	if again := name("push/push.go", "gate/gate.go", "app/pushgate.go"); again != both {
		t.Errorf("same vocabulary, different names: %q and %q", both, again)
	}
	if without := name("push/push.go", "app/pushgate.go"); without == both {
		t.Errorf("removing gate.go left the analyzer name %q", both)
	}
}

func TestBaseRequiresFamilies(t *testing.T) {
	if _, err := New(Options{Module: "example.com/m", Base: "main"}); err == nil {
		t.Fatal("expected an unused base to fail at construction")
	}
}

func TestNewRequiresModule(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("expected an empty module to fail at construction")
	}
}
