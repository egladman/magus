package guard

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestToolCacheUnscoped(t *testing.T) {
	const root = "/work/repo"
	deps := Dependencies{scope: workspaceScope{root: root, dir: root}}
	scoped := "GOLANGCI_LINT_CACHE=/work/repo/.magus/golangci-lint "

	denied := func(command, resolved, why string) ShellVerdict {
		return ShellVerdict{
			Deny: fmt.Sprintf("magus guard denied `%s`; [MGS2014] %s; run `magus run golangci-lint <project>`, "+
				"which keeps the cache in /work/repo/.magus/golangci-lint", resolved, why),
			Why:  "A cache shared with other checkouts answers from their results and hides findings this checkout would report: one shared lint cache held 10,202 paths from 5 other checkouts.",
			Rule: denyRule{Name: denyRuleRawTool, Arg: resolved},
		}
	}

	t.Run("unset", func(t *testing.T) {
		t.Setenv("GOLANGCI_LINT_CACHE", "")
		got := Evaluate(t.Context(), deps, ".magus/golangci-lint run ./...")
		want := denied("", "golangci-lint run ./...", "GOLANGCI_LINT_CACHE is unset, so the tool falls back to its shared user cache")
		want.Deny = "magus guard denied `golangci-lint run ./...` (what `.magus/golangci-lint run ./...` resolves to); " + want.Deny[len("magus guard denied `golangci-lint run ./...`; "):]
		assert.Equal(t, want, got)
	})

	t.Run("outside the checkout, inline", func(t *testing.T) {
		got := Evaluate(t.Context(), deps, "GOLANGCI_LINT_CACHE=/Users/x/Library/Caches/golangci-lint golangci-lint run")
		want := denied("", "golangci-lint run", "GOLANGCI_LINT_CACHE=/Users/x/Library/Caches/golangci-lint is outside the checkout /work/repo")
		want.Deny = "magus guard denied `golangci-lint run` (what `GOLANGCI_LINT_CACHE=/Users/x/Library/Caches/golangci-lint golangci-lint run` resolves to); " + want.Deny[len("magus guard denied `golangci-lint run`; "):]
		assert.Equal(t, want, got)
	})

	t.Run("outside the checkout, from the hook environment", func(t *testing.T) {
		t.Setenv("GOLANGCI_LINT_CACHE", "/shared/lint")
		got := Evaluate(t.Context(), deps, "golangci-lint run")
		assert.Equal(t, denied("", "golangci-lint run", "GOLANGCI_LINT_CACHE=/shared/lint is outside the checkout /work/repo"), got)
	})

	t.Run("scoped under the checkout passes", func(t *testing.T) {
		t.Setenv("GOLANGCI_LINT_CACHE", "")
		assert.Equal(t, ShellVerdict{}, Evaluate(t.Context(), deps, scoped+"golangci-lint run ./..."))
		assert.Equal(t, ShellVerdict{}, Evaluate(t.Context(), deps, fmt.Sprintf("env %sgolangci-lint run", scoped)))
	})

	t.Run("a relative cache resolves against the working directory", func(t *testing.T) {
		t.Setenv("GOLANGCI_LINT_CACHE", "")
		assert.Equal(t, ShellVerdict{}, Evaluate(t.Context(), deps, "GOLANGCI_LINT_CACHE=.magus/golangci-lint golangci-lint run"))
		got := Evaluate(t.Context(), deps, "GOLANGCI_LINT_CACHE=../other/lint golangci-lint run")
		assert.Equal(t, "golangci-lint run", got.Rule.Arg)
	})

	t.Run("help and a computed value pass", func(t *testing.T) {
		t.Setenv("GOLANGCI_LINT_CACHE", "")
		assert.Equal(t, ShellVerdict{}, Evaluate(t.Context(), deps, "golangci-lint run --help"))
		assert.Equal(t, ShellVerdict{}, Evaluate(t.Context(), deps, "golangci-lint version"))
		assert.Equal(t, ShellVerdict{}, Evaluate(t.Context(), deps, "GOLANGCI_LINT_CACHE=$(pwd)/.magus/golangci-lint golangci-lint run"))
	})
}
