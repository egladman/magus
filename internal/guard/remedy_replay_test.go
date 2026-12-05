package guard

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
)

// commandSpans are the backticked spans of text that read as a command: a
// program and an argument, or an environment prefix.
func commandSpans(text string) []string {
	var spans []string
	for i, part := range strings.Split(text, "`") {
		words := strings.Fields(part)
		if i%2 == 0 || len(words) < 2 {
			continue
		}
		switch first := words[0]; {
		case strings.Contains(first, "="), path.Base(first) == "magus", first == "git", first == "go":
			spans = append(spans, part)
		}
	}
	return spans
}

// sequenced reports text that hands its reader steps in order: a span, then
// another joined by "then" or by "each alone on its line".
func sequenced(text string) bool {
	parts := strings.Split(text, "`")
	for i := 2; i+1 < len(parts); i += 2 {
		if strings.Contains(parts[i], "then") || strings.Contains(parts[i], "each alone on its line") {
			return true
		}
	}
	return false
}

// asCheckout is text with the judging test binary's path read as the
// checkout's ./magus, the binary a remedy names outside a test.
func asCheckout(t *testing.T, text string) string {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	return strings.ReplaceAll(text, shellWord(exe), "./magus")
}

// replayLine is the one command a denial's verdict line hands its reader.
func replayLine(t *testing.T, denial string) string {
	t.Helper()
	say, _, _ := strings.Cut(asCheckout(t, denial), "\n")
	spans := commandSpans(say)
	require.Len(t, spans, 1, "the verdict hands one command: %q", say)
	return spans[0]
}

func (s *ContractSkewSuite) TestEverySkewRemedyReplaysAsTheRoleThatRunsIt() {
	s.carryContract()
	declareCheckoutHook(s.T(), s.root)
	for _, lease := range []string{"", "worker"} {
		s.deps.lease = lease
		line := replayLine(s.T(), s.deny("touch notes.txt"))
		// A worker's line is the main session's to run.
		s.deps.lease = ""
		s.Empty(s.deny(line), "lease %q: %s", lease, line)
	}
}

func (s *ContractSkewSuite) TestTheFallbackReplaysForTheRoot() {
	s.carryContract()
	line := replayLine(s.T(), s.deny("touch notes.txt"))
	s.Equal("magus self update", line)
	s.Empty(s.deny(line))
}

func TestEveryStaleRemedyReplaysAsTheRoleThatRunsIt(t *testing.T) {
	root := t.TempDir()
	declareCheckoutHook(t, root)
	require.NoError(t, os.WriteFile(filepath.Join(root, "magus"), []byte("#!/bin/sh\n"), 0o755))
	at := magusRepoAt
	at.workspace = root
	for _, cause := range []unloadKind{unloadStale, unloadNoBinary} {
		for _, call := range []judgedCall{{what: "this command", builds: true}, {what: "this command", lease: "lease-a"}} {
			d := staleBinaryDenial(t.Context(), call, cause, nil, true, root)
			line := replayLine(t, d.Say)
			assert.True(t, recoveryLine(t.Context(), line, DialectBash, "", true, at), "lease %q: %s", call.lease, line)
			assert.NotContains(t, d.Say, " then ")
			assert.NotContains(t, d.full(), "job pin")
		}
	}
}

func TestThePlacementRemedyRunsTheCheckoutBootstrapScript(t *testing.T) {
	root := t.TempDir()
	declareCheckoutHook(t, root)
	fix := placementFix(t.Context(), root, jobtypes.Job{ID: "lease-a"}, false)
	assert.Contains(t, fix, fmt.Sprintf("buzz %s -- -C %s", testCheckoutHook, root))
	assert.Len(t, commandSpans(asCheckout(t, fix)), 1, fix)
	assert.NotContains(t, fix, "job pin")
	assert.NotContains(t, fix, "job advance")
}

// Catches is the one line a reader meets; Why is reasoning that may quote
// several commands, so only Catches is held to one.
func TestNoCatalogRowHandsASequence(t *testing.T) {
	for _, e := range ruleDocRegistry {
		text := e.doc.Catches
		assert.False(t, sequenced(text), "rule %s hands steps in order: %q", e.doc.Name, text)
		assert.LessOrEqual(t, len(commandSpans(text)), 1, "rule %s holds two command spans: %q", e.doc.Name, text)
	}
}
