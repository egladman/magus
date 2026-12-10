package guard

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/fixture"
	"github.com/egladman/magus/internal/jobs"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
)

// grantRows are two live parentless rows, so a root session holding either commits from
// its own checkout and hooks-off is the only rule a --no-verify commit meets.
func grantRows() (granted, other jobtypes.Job) {
	granted, other = narrowLease(), narrowLease()
	granted.ID, other.ID = "guard/granted", "guard/other"
	return granted, other
}

func TestGrantedHooksOffAdvisesForThatLeaseAlone(t *testing.T) {
	granted, other := grantRows()
	ctx, root := fleetFixture(t, granted, other)
	at := ctx.Value(locationKey{}).(location)
	store := jobs.NewStore(jobs.Location{CacheDir: at.cacheDir, StateBase: fixture.StateBase(t), Root: root, Actor: &jobtypes.Actor{}})
	_, err := store.Grant(t.Context(), granted.ID, string(denyRuleHooksOff), 0)
	require.NoError(t, err)

	line := bashCall(t, "s1", "", "git commit --no-verify -m x")
	v := Judge(ctx, Dependencies{}, Request{Input: line, Host: "claude-code", Lease: granted.ID})
	require.Equal(t, verdict.Judgment{Decision: verdict.Advise, Rule: string(denyRuleHooksOff)}, judgedAs(v), "the grant lowers hooks-off: %s", v.Reason)
	assert.Contains(t, v.Context, "grant")
	assert.Contains(t, v.Context, "until the job ends")

	v = Judge(ctx, Dependencies{}, Request{Input: line, Host: "claude-code", Lease: other.ID})
	assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleHooksOff)}, judgedAs(v), "another lease's call is still refused")

	_, err = store.Revoke(t.Context(), granted.ID, string(denyRuleHooksOff))
	require.NoError(t, err)
	v = Judge(ctx, Dependencies{}, Request{Input: line, Host: "claude-code", Lease: granted.ID})
	assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleHooksOff)}, judgedAs(v), "a revoked grant lowers nothing")
}

func TestAgentGrantIsRefused(t *testing.T) {
	granted, _ := grantRows()
	ctx, _ := fleetFixture(t, granted)

	for _, line := range []string{
		"magus job grant guard/granted hooks-off",
		"./magus job grant --revoke guard/granted hooks-off",
		"/usr/local/bin/magus -C /tmp job grant guard/granted hooks-off --for 1h",
		"cd /tmp && magus job grant guard/granted hooks-off",
		"env A=1 magus job grant guard/granted hooks-off",
		"bash -c 'magus job grant guard/granted hooks-off'",
	} {
		for _, lease := range []string{"", granted.ID} {
			v := Judge(ctx, Dependencies{}, Request{Input: line, Lease: lease})
			assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleGrantIsAPersons)}, judgedAs(v), "%q under %q", line, lease)
		}
	}
	for _, line := range []string{"magus job ls", "echo magus job grant", "magus describe rules"} {
		assert.False(t, denyAgentGrant(line, DialectBash).refused(), "%q", line)
	}
}

func TestAgentWaiveIsRefusedAsAGrant(t *testing.T) {
	for _, line := range []string{
		"magus job grant --commit HEAD push-unverified --reason ci-down",
		"./magus job grant --commit HEAD --revoke push-unverified",
		"bash -c 'magus job grant --commit abc1234 push-unverified --reason x'",
	} {
		granted, _ := grantRows()
		ctx, _ := fleetFixture(t, granted)
		for _, lease := range []string{"", granted.ID} {
			v := Judge(ctx, Dependencies{}, Request{Input: line, Lease: lease})
			assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleGrantIsAPersons)}, judgedAs(v), "%q under %q", line, lease)
		}
	}
}

// waivedPush judges `git push` at revision in a workspace whose run log records no gate,
// after fill writes waivers to its store.
func waivedPush(t *testing.T, revision string, fill func(context.Context, *jobs.Store)) verdict.Judgment {
	t.Helper()
	ctx, root := fleetFixture(t)
	at := ctx.Value(locationKey{}).(location)
	require.NoError(t, os.MkdirAll(filepath.Join(at.cacheDir, cache.RunsDir), 0o755))
	fill(t.Context(), jobs.NewStore(jobs.Location{CacheDir: at.cacheDir, StateBase: fixture.StateBase(t), Root: root, Actor: &jobtypes.Actor{}}))
	deps := Dependencies{Revision: func(context.Context, string, string) string { return revision }}
	return Judge(ctx, deps, Request{Input: "git push origin HEAD", RendersAsk: true})
}

func TestGateWaiverLetsThatCommitAloneThrough(t *testing.T) {
	const waived = "abc1234def567890abc1234def567890abc12345"
	waive := func(ctx context.Context, store *jobs.Store) {
		w, err := waiveGate(ctx, store, waived, "CI gates the release branch")
		require.NoError(t, err)
		assert.Equal(t, gateWaiver{Commit: waived, By: w.By, At: w.At, Reason: "CI gates the release branch"}, w)
		assert.NotZero(t, w.At)
	}

	v := waivedPush(t, "abc1234", waive)
	assert.NotEqual(t, string(denyRulePushUnverified), v.Rule, "the waived commit goes out: %s", v.Reason)
	assert.NotEqual(t, verdict.Deny, v.Decision)
	assert.Contains(t, v.Context, "abc1234 goes out ungated under the waiver")
	assert.Contains(t, v.Context, ": CI gates the release branch")

	v = waivedPush(t, "fed9876", waive)
	assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRulePushUnverified)}, judgedAs(v), "another commit is still refused")

	v = waivedPush(t, "abc1234", func(ctx context.Context, store *jobs.Store) {
		waive(ctx, store)
		_, err := appendGateWaiver(ctx, store, gateWaiver{Commit: waived, Revoked: true})
		require.NoError(t, err)
	})
	assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRulePushUnverified)}, judgedAs(v), "a revoked waiver covers nothing")
}

func TestGateWaiverIsAPersonsKeystroke(t *testing.T) {
	_, root := fleetFixture(t)
	leased := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), Root: root, Actor: &jobtypes.Actor{Lease: "guard/worker"}})
	_, err := waiveGate(t.Context(), leased, "abc1234def5678", "skip")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `acts under lease "guard/worker"`)

	person := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), Root: root, Actor: &jobtypes.Actor{}})
	_, err = waiveGate(t.Context(), person, "abc1234def5678", " ")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--reason")
}

func TestWaiverNoteNamesWhoWhenAndWhy(t *testing.T) {
	w := gateWaiver{Commit: "abc1234def5678", By: jobtypes.Origin{User: "eli"}, At: time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC).Unix(), Reason: "CI is down"}
	want := fmt.Sprintf("magus workspace: abc1234 goes out ungated under the waiver %s typed at 2026-10-24T12:00:00Z: CI is down", w.By.Label())
	assert.Equal(t, want, waiverNote("abc1234", w))
}
func TestGateWaiverCoverageItsCommitAlone(t *testing.T) {
	w := gateWaiver{Commit: "abc1234def5678", Reason: "CI is down"}
	for commit, want := range map[string]bool{
		"abc1234def5678": true,
		"abc1234":        true,
		"abc123":         false,
		"abc1235":        false,
		"":               false,
		"fff1234def5678": false,
	} {
		assert.Equal(t, want, w.Covers(commit), "%q", commit)
	}
	w.Revoked = true
	assert.False(t, w.Covers("abc1234def5678"), "a revoked waiver covers nothing")
	assert.Equal(t, "abc1234def5678", w.Key())
}
