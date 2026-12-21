package doctor

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/types/check"
)

// TestCheckRecurringGuardDenialsReportsNoTrailAsClean covers the common case: a
// workspace with no activity trail yet, or one with only one-off denials that
// never crossed NeedsReview's threshold.
func TestCheckRecurringGuardDenialsReportsNoTrailAsClean(t *testing.T) {
	root := t.TempDir()

	got := (&runner{root: root}).checkRecurringGuardDenials(t.Context())

	assert.Equal(t, check.Check{
		Name:    "recurring-guard-denials",
		Status:  check.OK,
		Message: "no guard denial has recurred across sessions",
	}, got)
}

// TestCheckRecurringGuardDenialsIgnoresAOneOffDenial pins that a single denial, well
// under NeedsReview's threshold, is not reported: a one-off is a correction in
// progress, not a recurring pattern.
func TestCheckRecurringGuardDenialsIgnoresAOneOffDenial(t *testing.T) {
	root := t.TempDir()
	recordGuardDenial(t, filepath.Join(root, ".magus"), "claude-code", "session-1")

	got := (&runner{root: root}).checkRecurringGuardDenials(t.Context())

	assert.Equal(t, check.Check{
		Name:    "recurring-guard-denials",
		Status:  check.OK,
		Message: "no guard denial has recurred across sessions",
	}, got)
}

// TestCheckRecurringGuardDenialsReportsFactsOnly pins the shape this check reports
// after the agent-improve advice layer was removed: rule, tool, denial count,
// session count, and later run requests where observed. No destination, no confidence, no
// advice text; a human reads the facts and decides.
func TestCheckRecurringGuardDenialsReportsFactsOnly(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, ".magus")
	recordGuardDenial(t, base, "claude-code", "session-1")
	recordGuardDenial(t, base, "claude-code", "session-1")
	recordGuardDenial(t, base, "claude-code", "session-1")
	recorder.AppendAgentCommand(withSecrets(context.Background()), base, recorder.AgentCommand{
		Host: "claude-code", Session: "session-1", Tool: "shell.command",
		Command: "magus run test .", Decision: verdict.Defer,
	})

	got := (&runner{root: root}).checkRecurringGuardDenials(t.Context())

	assert.Equal(t, check.Check{
		Name:     "recurring-guard-denials",
		Status:   check.Advice,
		Evidence: check.EvidenceInferred,
		Message:  "1 guard rule(s) denied the same shape more than once; the friction is real whether the rule is right or the reader is",
		Details:  []string{"raw-tool on shell.command: 3 denial(s) across 1 session(s), later magus run request observed in 1/1 sessions"},
	}, got)
}

// TestCheckRecurringGuardDenialsCountsTwoSessionsWithoutClaimingFollowUp covers the
// other NeedsReview path (two sessions rather than three same-session repeats), and
// that only raw-tool tracks later run requests.
func TestCheckRecurringGuardDenialsCountsTwoSessionsWithoutClaimingFollowUp(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, ".magus")
	for _, session := range []string{"first", "second"} {
		recordGuardDenial(t, base, "codex", session)
		recorder.AppendAgentCommand(withSecrets(context.Background()), base, recorder.AgentCommand{
			Host: "codex", Session: session, Tool: "shell.command", Command: "git clean -fd",
			Decision: verdict.Deny, Rule: "whole-tree",
		})
	}

	got := (&runner{root: root}).checkRecurringGuardDenials(t.Context())

	assert.Equal(t, check.Check{
		Name:     "recurring-guard-denials",
		Status:   check.Advice,
		Evidence: check.EvidenceInferred,
		Message:  "2 guard rule(s) denied the same shape more than once; the friction is real whether the rule is right or the reader is",
		Details: []string{
			"raw-tool on shell.command: 2 denial(s) across 2 session(s), later magus run request observed in 0/2 sessions",
			"whole-tree on shell.command: 2 denial(s) across 2 session(s)",
		},
	}, got)
}

// recordGuardDenial appends one raw-tool denial for host/session, matching the shape
// the guard writes to the activity trail on a real deny.
func recordGuardDenial(t *testing.T, base, host, session string) {
	t.Helper()
	recorder.AppendAgentCommand(withSecrets(context.Background()), base, recorder.AgentCommand{
		Host: host, Session: session, Tool: "shell.command", Command: "go test ./...",
		Decision: verdict.Deny, Reason: "run through magus", Rule: "raw-tool",
	})
}
