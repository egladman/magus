package langservice

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// names flattens modules to their names for set assertions.
func names(mods []Module) []string {
	out := make([]string, len(mods))
	for i, m := range mods {
		out[i] = m.Name
	}
	return out
}

func TestExcludedModules(t *testing.T) {
	// The playground registers the pure-compute modules plus magus (wired as a
	// global), and the Buzz-implemented modules dry vets. Everything else in the
	// manifest is reference-only there.
	//
	// This list mirrors the WASM-capable entries of
	// internal/interp/bindings/gen/modules_wasm.go plus dry.PlaygroundSourceModules,
	// which is what the playground actually installs. Keep them together when a module
	// is added: the list went stale once already, when the stdlib expansion added
	// thirteen modules and nothing here noticed, so every one of them read as
	// "excluded", which would have told a playground user that base64 and math were
	// unavailable.
	available := []string{
		"platform", "crypto", "env", "json", "time", "fmt", "markdown", "charm",
		"path", "strings", "semver", "yaml", "template", "toml", "uuid", "xml",
		"base64", "csv", "diff", "hex", "ini", "log", "math", "merge", "sort", "url",
		"flags", "html",
		"magus",
		"result",  // pure Buzz: it imports nothing, and diagram imports it
		"diagram", // pure Buzz: it takes magus\ records as values and calls no host module
	}
	got := names(ExcludedModules(available))
	assert.ElementsMatch(t, []string{
		"os", "fs", "vcs", "archive", "http", // process / filesystem / network
		"net", "proc", "term", // same three categories, added later
		"image",      // writes layouts to disk and pushes to a registry
		"container",  // runs a process through the container API
		"buzz",       // reads a Buzz file from disk
		"lcov",       // reads a coverage file from disk
		"pipe",       // reads and writes the process's own stdio
		"disk",       // samples space, removes worktrees and trims build caches
		"checkout",   // reads the repository's checkouts and the job store
		"mergequeue", // builds candidates and runs targets in a sandboxed box
		// The terminal UI library draws on a terminal, which a browser lacks.
		"termkit", "layout", "notify", "pick", "progress", "screen",
		"recorder", "splice", // registered only in native builds
		// Buzz modules dry.PlaygroundSourceModules does not list.
		"modeltiers",
		"magus/analyzer/adapter", "magus/analyzer/analyzer", "magus/analyzer/filename",
		"magus/analyzer/finding", "magus/analyzer/fix",
		"magus/analyzer/generated-code-lives-in-gen", "magus/analyzer/generated-go-packages-name-their-owner",
		"magus/analyzer/golang", "magus/analyzer/golangci",
		"magus/analyzer/lockfiles-are-sorted", "magus/analyzer/magusfiles-hold-no-tests",
		"magus/analyzer/markdown-carries-no-mermaid", "magus/analyzer/package-install-targets-never-replay",
		"magus/analyzer/package-manifests-carry-no-scripts", "magus/analyzer/policy", "magus/analyzer/runner",
		"magus/analyzer/stubs-never-reach-main", "magus/analyzer/support",
	}, got, "only the process/filesystem/network modules and unvetted Buzz modules should be excluded")

	// magus is available here (it is in the set), so it must never be reported as
	// excluded: the point of sourcing the set from real registration.
	assert.NotContains(t, got, "magus")
}
