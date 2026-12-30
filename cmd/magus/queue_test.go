package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"gopkg.in/yaml.v3"

	"github.com/egladman/magus"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/gen/typestest"
	"github.com/egladman/magus/internal/queue"
	"github.com/egladman/magus/internal/queue/types"
	"github.com/egladman/magus/libs/clikit/exit"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/testkit"
	magustypes "github.com/egladman/magus/types"
)

var queueBase = strings.Repeat("b", 40)

// queueDate dates every commit the queue tests name.
var queueDate = time.Unix(1_788_000_000, 0).UTC()

func queueHead(id string) string { return strings.Repeat("0", 39) + id }

// queueProvider approves every change at the commit asked about, lists CHANGES, merges
// nothing, and lists RUN as every validation run's artifacts.
const queueProvider = `
import "mergequeue/types";
export fun describe(req: QueueDescribeRequest) > any {
    return {"capabilities": {"stackMerge": "sequential", "linearStacks": false, "methods": ["squash"], "requiredApprovals": 0, "queueLabel": "merge: ",
        "committer": {"name": "bot", "email": "bot@example.invalid"}}};
}
export fun list_changes(req: QueueListChangesRequest) > any {
    return {"changes": CHANGES, "merged": [<any>], "unqueued": [<any>]};
}
export fun approval_at(req: QueueApprovalRequest) > any {
    return {"approved": true, "head": req.commit, "base": "main", "method": req.method, "queued": true, "branchSharedWith": [<str>]};
}
export fun list_green(req: QueueListGreenRequest) > any { return [<any>]; }
export fun post_status(req: QueueStatusRequest) > Ack { return Ack{ ok = true }; }
export fun retarget(req: QueueRetargetRequest) > Ack { return Ack{ ok = true }; }
export fun kick_back(req: QueueKickBackRequest) > Ack { return Ack{ ok = true }; }
export fun mark(req: QueueMarkRequest) > Ack { return Ack{ ok = true }; }
export fun merge_change(req: QueueMergeRequest) > any { return {"merged": false, "reason": "the test merges nothing"}; }
export fun list_artifacts(req: QueueListArtifactsRequest) > any {
    final run = {"repo": "acme/widgets", "headRepo": "acme/widgets", "headBranch": "main", "event": "push", "branchEvent": true,
        "definition": ".github/workflows/queue.yaml"};
    return {"run": run, "complete": true, "headers": {"Authorization": "Bearer tok"}, "artifacts": RUN};
}
`

// queueFixture is a checkout the queue runs in: a directory whose version control is a
// mock, and a provider script written into it.
type queueFixture struct {
	*testkit.Workspace
	root     string
	vcs      *typestest.MockVCSDriver
	provider string
}

func newQueueFixture(t *testing.T, changes, run string) *queueFixture {
	t.Helper()
	w := testkit.NewWorkspace(t)
	f := &queueFixture{Workspace: w, root: w.Root(), vcs: typestest.NewMockVCSDriver(t)}
	opened := queueOpenVCS
	queueOpenVCS = func(_ context.Context, root, name, remote string) (magustypes.VCSDriver, error) {
		assert.Equal(t, f.root, root)
		assert.Equal(t, "git", name)
		assert.Equal(t, "origin", remote)
		return f.vcs, nil
	}
	t.Cleanup(func() { queueOpenVCS = opened })
	if changes == "" {
		changes = "[<any>]"
	}
	if run == "" {
		run = "[<any>]"
	}
	f.provider = f.Write("local.buzz", strings.NewReplacer("CHANGES", changes, "RUN", run).Replace(queueProvider))
	return f
}

// run runs `magus --root <root> queue args...` and returns its stdout.
func (f *queueFixture) run(t *testing.T, stdin string, args ...string) ([]byte, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := runQueue(t.Context(), f.root, args, strings.NewReader(stdin), &stdout, &stderr)
	t.Logf("magus queue %s\nstderr:\n%s", strings.Join(args, " "), stderr.String())
	return stdout.Bytes(), err
}

func queueEvents(t *testing.T, out []byte) []queue.Event {
	t.Helper()
	var evs []queue.Event
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		var e queue.Event
		require.NoError(t, json.Unmarshal(sc.Bytes(), &e), "stdout is JSONL only: %q", sc.Text())
		evs = append(evs, e)
	}
	return evs
}

func TestQueueInspectorFlag(t *testing.T) {
	f := newQueueFixture(t, "", "")
	for _, verb := range []string{"plan", "validate", "apply", "reviews"} {
		var help bytes.Buffer
		err := runQueue(t.Context(), f.root, []string{verb, "--help"}, nil, io.Discard, &help)
		require.ErrorIs(t, err, flag.ErrHelp, verb)
		require.Contains(t, help.String(), "--inspector command", verb)
		require.Contains(t, help.String(), "magus workspace at --root", verb)

		_, err = f.run(t, "", verb, "--facts", "true")
		require.ErrorContains(t, err, "flag provided but not defined: -facts", verb)
	}

	_, err := f.run(t, emptyPlan(t, f), "validate", "--stdin", "--inspector", "true", "--target", "ci", "--", "true")
	require.ErrorContains(t, err, "--target has no effect with --inspector")
}

// A misuse is refused before anything is opened: the mock expects no call.
func TestQueueMisuseIsAUsageError(t *testing.T) {
	withOutput(t, "")
	f := newQueueFixture(t, "", "")
	for name, args := range map[string][]string{
		"no subcommand":            {},
		"an unknown subcommand":    {"frobnicate"},
		"list is ls":               {"list", "--provider", "github", "--base", "main"},
		"ls without --base":        {"ls", "--provider", "github"},
		"ls with an operand":       {"ls", "--provider", "github", "--base", "main", "extra"},
		"apply without a source":   {"apply", "--provider", "github"},
		"apply with two sources":   {"apply", "--provider", "github", "s", "t"},
		"apply without provider":   {"apply", "s"},
		"an unknown scheme":        {"apply", "--provider", "github", "gitlab:a/b/pipelines/7"},
		"--interval with --once":   {"apply", "--provider", "github", "--once", "--interval", "1s", "s"},
		"a zero --interval":        {"apply", "--provider", "github", "--interval", "0s", "s"},
		"a committer without one":  {"apply", "--provider", "github", "--committer", "nobody", "s"},
		"plan without --out":       {"plan", "--provider", "github"},
		"plan without a provider":  {"plan", "--out", "p"},
		"plan with an operand":     {"plan", "--provider", "github", "--out", "p", "extra"},
		"a zero depth":             {"plan", "--provider", "github", "--out", "p", "--depth", "0"},
		"validate without a gate":  {"validate", "--stdin", "--verdicts", "v"},
		"validate without --stdin": {"validate", "--verdicts", "v", "--", "true"},
		"-o where nothing renders": {"plan", "--provider", "github", "--out", "p", "-o", "json"},
		"reviews without a change": {"reviews", "--provider", "github", "--base", "main"},
		"reviews without a base":   {"reviews", "--provider", "github", "--change", "7"},
		"reviews with an operand":  {"reviews", "--provider", "github", "--base", "main", "--change", "7", "extra"},
	} {
		_, err := f.run(t, "", args...)
		require.Equal(t, exit.Usage, exit.Code(err), name)
	}
	// validate runs the changes' code, so it takes no provider at all.
	_, err := f.run(t, "", "validate", "--provider", "github", "--stdin", "--verdicts", "v", "--", "true")
	require.ErrorContains(t, err, "flag provided but not defined: -provider")
	// The gate is the argv after --: no flag names one, sets it up or reproduces it.
	for flag, args := range map[string][]string{
		"-reproduce-gate": {"apply", "--provider", "github", "--base", "main", "--reproduce-gate", "make", "s"},
		"-gate":           {"validate", "--stdin", "--gate", "true", "--verdicts", "v"},
		"-setup":          {"validate", "--stdin", "--setup", "true", "--", "true"},
	} {
		_, err = f.run(t, "", args...)
		require.ErrorContains(t, err, "flag provided but not defined: "+flag)
	}
	_, err = f.run(t, "", "gate", "--setup", "true", "--", "true")
	require.ErrorContains(t, err, "flag provided but not defined: -setup")
	// A candidate's caches, the local tier and the spells' alike, stay in its box:
	// validate and apply carry none out of it.
	for _, verb := range [][]string{{"validate", "--stdin", "--verdicts", "v", "--", "true"}, {"apply", "--provider", "github", "s"}} {
		_, err = f.run(t, "", slices.Concat(verb[:1], []string{"--cache", "c"}, verb[1:])...)
		require.ErrorContains(t, err, "flag provided but not defined: -cache", verb[0])
	}
}

// Without the runner's credentials or a trust set, --remote-cache-read would gate every
// candidate cold, or replay what nobody signed; both are refused before anything runs.
func TestQueueValidateRemoteCacheReadRefusesWhatItCannotServe(t *testing.T) {
	was := globalCfg.Cache.Remote
	t.Cleanup(func() { globalCfg.Cache.Remote = was })
	keys := config.CacheRemote{TrustedKeys: []string{"4VhfiMjDLmoVolYdjgPHwpHjw9+aGnoHe87P6V3inAk="}}
	f := newQueueFixture(t, "", "")
	for name, tc := range map[string]struct {
		url, token string
		remote     config.CacheRemote
		want       string
	}{
		"no credentials": {remote: keys, want: "ACTIONS_RESULTS_URL or ACTIONS_RUNTIME_TOKEN is not set"},
		"no token":       {url: "https://results.example/", remote: keys, want: "ACTIONS_RUNTIME_TOKEN is not set"},
		"no url":         {token: "t", remote: keys, want: "ACTIONS_RESULTS_URL or"},
		"no trusted key": {url: "https://results.example/", token: "t", want: "cache.remote.trusted_keys names none"},
		"unverified": {url: "https://results.example/", token: "t", want: "cache.remote.insecure turns that check off",
			remote: config.CacheRemote{TrustedKeys: keys.TrustedKeys, Insecure: true, InsecureReason: "r"}},
	} {
		t.Setenv("ACTIONS_RESULTS_URL", tc.url)
		t.Setenv("ACTIONS_RUNTIME_TOKEN", tc.token)
		globalCfg.Cache.Remote = tc.remote
		verdicts := filepath.Join(f.root, "verdicts-"+strings.ReplaceAll(name, " ", "-"), "verdicts.jsonl")
		_, err := f.run(t, "", "validate", "--stdin", "--verdicts", verdicts, "--remote-cache-read", "--", "true")
		require.Equal(t, exit.Usage, exit.Code(err), name)
		assert.ErrorContains(t, err, tc.want, name)
		assert.NoDirExists(t, filepath.Dir(verdicts), "%s: refused before anything is written", name)
	}
}

// Hooks take the proxy's URL and stand-in, the base's trust set, verification on and
// remote writes off; the runner's token appears nowhere in what they are handed.
func TestQueueCacheReadHandsHooksTheProxyAndPinsTheTrustSet(t *testing.T) {
	upstream := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(upstream.Close)
	t.Setenv("ACTIONS_RESULTS_URL", upstream.URL+"/")
	t.Setenv("ACTIONS_RUNTIME_TOKEN", "real-runtime-token")
	proxy, env, err := queueCacheRead(config.CacheRemote{TrustedKeys: []string{"k1", "k2"}}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = proxy.Close() })
	assert.Equal(t, []string{
		"ACTIONS_RESULTS_URL=" + proxy.URL,
		"ACTIONS_RUNTIME_TOKEN=" + proxy.Token.Reveal(),
		"MAGUS_CACHE_REMOTE_TRUSTED_KEYS=k1,k2",
		"MAGUS_CACHE_REMOTE_INSECURE=false",
		"MAGUS_CACHE_REMOTE_WRITE_ENABLED=false",
	}, env)
	assert.NotContains(t, strings.Join(env, "\n"), "real-runtime-token")
	assert.NotContains(t, strings.Join(env, "\n"), upstream.URL)
}

func withOutput(t *testing.T, format string) {
	t.Helper()
	prev := global.output
	t.Cleanup(func() { global.output = prev })
	global.output = format
}

// The three steps as a workflow drives them, over nothing to merge: every path the
// flags name resolves against the checkout.
func TestQueueStepsResolvePathsAgainstTheCheckout(t *testing.T) {
	f := newQueueFixture(t, "", "")
	f.vcs.EXPECT().FetchRef(mock.Anything, f.root, "origin", "refs/heads/main").Return(queueBase, nil)
	f.vcs.EXPECT().FindCommit(mock.Anything, f.root, queueBase).Return(magustypes.Commit{ID: queueBase, Date: queueDate}, nil)
	f.vcs.EXPECT().Checkouts(mock.Anything, f.root).Return(nil, nil)
	var changes bytes.Buffer
	require.NoError(t, queue.WriteChanges(&changes, types.Changes{Base: "main"}))

	out, err := f.run(t, changes.String(), "plan", "--provider", "local.buzz", "--out", "plan.json", "--inspector", "true")
	require.NoError(t, err)
	evs := queueEvents(t, out)
	require.Len(t, evs, 1)
	assert.Equal(t, "no change carries merge intent against main", evs[0].Reason)
	require.FileExists(t, filepath.Join(f.root, "plan.json"))

	plan, err := os.ReadFile(filepath.Join(f.root, "plan.json"))
	require.NoError(t, err)
	_, err = f.run(t, string(plan), "validate", "--stdin", "--verdicts", "verdicts/verdicts.jsonl", "--inspector", "true", "--", "true")
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(f.root, "verdicts", queue.PlanFile))
	batch, err := (&queue.VerdictDir{Path: filepath.Join(f.root, "verdicts")}).Poll(t.Context())
	require.NoError(t, err)
	assert.Empty(t, batch.Rejected, "the stream ended, counting no verdict")

	f.vcs.EXPECT().RemoteURL(mock.Anything, f.root, "origin").Return("", nil)
	_, err = f.run(t, "", "apply", "--provider", "local.buzz", "--base", "main", "--inspector", "true", "--once", "verdicts")
	require.NoError(t, err)
}

// emptyPlan is the plan the queue writes over nothing to merge.
func emptyPlan(t *testing.T, f *queueFixture) string {
	t.Helper()
	f.vcs.EXPECT().FetchRef(mock.Anything, f.root, "origin", "refs/heads/main").Return(queueBase, nil)
	f.vcs.EXPECT().FindCommit(mock.Anything, f.root, queueBase).Return(magustypes.Commit{ID: queueBase, Date: queueDate}, nil)
	f.vcs.EXPECT().Checkouts(mock.Anything, f.root).Return(nil, nil).Maybe()
	var changes bytes.Buffer
	require.NoError(t, queue.WriteChanges(&changes, types.Changes{Base: "main"}))
	_, err := f.run(t, changes.String(), "plan", "--provider", "local.buzz", "--out", "plan.json", "--inspector", "true")
	require.NoError(t, err)
	plan, err := os.ReadFile(filepath.Join(f.root, "plan.json"))
	require.NoError(t, err)
	return string(plan)
}

type queueValidateEnvSuite struct{ suite.Suite }

func TestQueueValidateEnvSuite(t *testing.T) { suite.Run(t, new(queueValidateEnvSuite)) }

func (s *queueValidateEnvSuite) TestAcceptsEnvLikeGate() {
	t := s.T()
	f := newQueueFixture(t, "", "")
	plan := emptyPlan(t, f)
	t.Setenv("TZ", "Australia/Lord_Howe")
	_, err := f.run(t, plan, "validate", "--stdin", "--verdicts", "verdicts/verdicts.jsonl", "--inspector", "true", "--env", "TZ,MAGUS_LOG_STREAM", "--", "true")
	s.Require().NoError(err)
}

func (s *queueValidateEnvSuite) TestRefusesWhatWouldMoveTheBox() {
	t := s.T()
	f := newQueueFixture(t, "", "")
	plan := emptyPlan(t, f)
	_, err := f.run(t, plan, "validate", "--stdin", "--verdicts", "verdicts/verdicts.jsonl", "--inspector", "true", "--env", "HOME", "--", "true")
	s.Require().Equal(exit.Usage, exit.Code(err))
	s.ErrorContains(err, "magus queue validate: --env")
}

type queueGateSuite struct{ suite.Suite }

func TestQueueGateSuite(t *testing.T) { suite.Run(t, new(queueGateSuite)) }

func (s *queueGateSuite) TestGateRefusesAStdinFileItCannotRead() {
	t := s.T()
	f := newQueueFixture(t, "", "")
	_, err := f.run(t, "", "gate", "--stdin-file", "missing.json", "--", "true")
	s.Require().Equal(exit.Usage, exit.Code(err))
	s.ErrorContains(err, "magus queue gate: --stdin-file")
}

// Without --verdicts the stream owns stdout: the plan's verdicts and then its end record.
func (s *queueGateSuite) TestValidateWritesTheStreamToStdoutWithoutVerdicts() {
	t := s.T()
	f := newQueueFixture(t, "", "")
	plan := emptyPlan(t, f)
	out, err := f.run(t, plan, "validate", "--stdin", "--inspector", "true", "--", "true")
	s.Require().NoError(err)
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	s.Require().Len(lines, 1, "a plan admitting nothing holds the end record alone")
	s.Contains(lines[0], `"count":0`)
	s.Contains(lines[0], queueBase)
}

// A plan whose provider builds candidates itself is not judged: exit 3, naming the
// provider and the command to run instead.
func (s *queueGateSuite) TestValidateRefusesANativeQueueByNameAsUnjudged() {
	t := s.T()
	f := newQueueFixture(t, "", "")
	plan, err := queue.ReadPlan(strings.NewReader(emptyPlan(t, f)))
	s.Require().NoError(err)
	plan.NativeQueue = "github"
	var raw bytes.Buffer
	s.Require().NoError(queue.WritePlan(&raw, plan))
	_, err = f.run(t, raw.String(), "validate", "--stdin", "--verdicts", "verdicts/verdicts.jsonl", "--inspector", "true", "--", "magus", "run", "ci")
	s.Require().Error(err)
	s.Equal(validateUnjudged, exit.Code(err))
	s.ErrorContains(err, `provider "github" builds candidates`)
	s.ErrorContains(err, "magus run ci")
}

// runMagusAction runs the magus action's command step as GitHub runs a bash step. The
// magus on PATH prints each argument it got on a line of its own.
func runMagusAction(t *testing.T, command string) (string, error) {
	t.Helper()
	var action struct {
		Runs struct {
			Steps []workflowStep `yaml:"steps"`
		} `yaml:"runs"`
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "actions", "magus", "action.yml"))
	require.NoError(t, err)
	require.NoError(t, yaml.Unmarshal(raw, &action))
	i := slices.IndexFunc(action.Runs.Steps, func(s workflowStep) bool { return s.Name == "Run magus" })
	require.GreaterOrEqual(t, i, 0, "the magus action has no Run magus step")
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "magus"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0o755))
	cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", action.Runs.Steps[i].Run)
	cmd.Env = append(os.Environ(), fmt.Sprintf("PATH=%s%c%s", bin, os.PathListSeparator, os.Getenv("PATH")),
		"RUNNER_TEMP="+t.TempDir(), "INPUT_COMMAND="+command)
	out, err := cmd.Output()
	return string(out), err
}

func (s *queueGateSuite) TestTheMagusActionKeepsAQuotedWordWholeAndExpandsNothing() {
	out, err := runMagusAction(s.T(), `queue gate --stdin-file 'a plan.json' -- magus run $HOME * "a b"`)
	s.Require().NoError(err)
	s.Equal([]string{"queue", "gate", "--stdin-file", "a plan.json", "--", "magus", "run", "$HOME", "*", "a b"},
		strings.Split(strings.TrimSuffix(out, "\n"), "\n"))
}

func (s *queueGateSuite) TestTheMagusActionRunsNothingOnAnUnmatchedQuote() {
	out, err := runMagusAction(s.T(), `queue gate --stdin-file 'a plan.json -- magus run ci`)
	s.Require().Error(err)
	s.Empty(out)
}

func (s *queueValidateEnvSuite) TestRefusesBeforeTheVerdictsDirectoryHoldsAnything() {
	t := s.T()
	f := newQueueFixture(t, "", "")
	plan := emptyPlan(t, f)
	_, err := f.run(t, plan, "validate", "--stdin", "--verdicts", "verdicts/verdicts.jsonl", "--inspector", "true", "--env", "HOME", "--", "true")
	s.Require().Error(err)
	s.NoFileExists(filepath.Join(f.root, "verdicts", queue.PlanFile))
	s.NoFileExists(filepath.Join(f.root, "verdicts", "verdicts.jsonl"))
}

// validated writes a plan of one change into dir and its green verdict into the stream
// dir/1/verdicts.jsonl. The workflow's validate steps leave a directory so.
func validated(t *testing.T, dir string) {
	t.Helper()
	c := types.Change{ID: "1", Head: queueHead("1"), Base: "main", Method: types.MethodSquash, Affected: []string{"app"}}
	plan := types.Plan{Schema: types.SchemaPlan, Base: "main", BaseCommit: queueBase, CommitDate: queueDate, Depth: 1, Partitions: [][]types.Change{{c}}}
	s, err := queue.CreateVerdictStream(filepath.Join(dir, "1", "verdicts.jsonl"))
	require.NoError(t, err)
	require.NoError(t, s.Record(types.Verdict{BaseCommit: queueBase, Change: c, Decision: types.DecisionMerge, Onto: queueBase,
		CandidateCommit: strings.Repeat("c", 40), Method: types.MethodSquash, Depth: 1, Result: types.ResultPassed}, ""))
	require.NoError(t, s.End(queueBase))
	require.NoError(t, s.Close())
	require.NoError(t, writeQueueFile(filepath.Join(dir, queue.PlanFile), func(w io.Writer) error { return queue.WritePlan(w, plan) }))
}

func dryRun(t *testing.T) {
	was := globalCfg.DryRun
	t.Cleanup(func() { globalCfg.DryRun = was })
	globalCfg.DryRun = true
}

// A directory is a whole source: apply reads the plan validate wrote into it, and one
// without a plan is an error rather than an empty queue.
func TestQueueApplyReadsThePlanFromADirectoryAndRefusesOneWithout(t *testing.T) {
	f := newQueueFixture(t, "", "")
	f.vcs.EXPECT().Checkouts(mock.Anything, f.root).Return(nil, nil)
	f.vcs.EXPECT().RemoteURL(mock.Anything, f.root, "origin").Return("", nil)
	dryRun(t)
	validated(t, filepath.Join(f.root, "verdicts"))
	out, err := f.run(t, "", "apply", "--provider", "local.buzz", "--base", "main", "--inspector", "true", "--once", "verdicts")
	require.NoError(t, err)
	assert.Contains(t, string(out), "dry run: would merge candidate cccccccccccc")

	require.NoError(t, os.Remove(filepath.Join(f.root, "verdicts", queue.PlanFile)))
	for _, mode := range [][]string{{"--once"}, {"--interval", "10ms"}} {
		args := append(append([]string{"apply", "--provider", "local.buzz", "--base", "main", "--inspector", "true"}, mode...), "verdicts")
		_, err = f.run(t, "", args...)
		require.ErrorContains(t, err, fmt.Sprintf("magus queue apply: %s holds no plan.json", filepath.Join(f.root, "verdicts")), "%v", mode)
	}
}

// artifactRun serves each artifact, the zip of a directory, to a request carrying the
// provider's credential, and returns the provider's listing of them as a Buzz list.
func artifactRun(t *testing.T, artifacts map[string]string) string {
	t.Helper()
	zips := map[string][]byte{}
	var rows []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, ok := zips[req.URL.Path]
		if !ok || req.Header.Get("Authorization") != "Bearer tok" {
			http.NotFound(w, req)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	queueDownloads = srv.Client()
	t.Cleanup(func() { queueDownloads = nil })
	for name, dir := range artifacts {
		p := fmt.Sprintf("/%s.zip", strconv.Itoa(len(zips)))
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		require.NoError(t, zw.AddFS(os.DirFS(dir)))
		require.NoError(t, zw.Close())
		zips[p] = buf.Bytes()
		rows = append(rows, fmt.Sprintf("{\"name\": \"%s\", \"url\": \"%s%s\"}", name, srv.URL, p))
	}
	if len(rows) == 0 {
		return ""
	}
	return fmt.Sprintf("[%s]", strings.Join(rows, ", "))
}

// The apply workflow's shape: apply reads the plan and the verdicts from a validation
// run's artifacts, as upload-artifact packed validate's output.
func TestQueueApplyFollowsARun(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "verdicts")
	validated(t, dir)
	planDir := t.TempDir()
	require.NoError(t, os.Rename(filepath.Join(dir, queue.PlanFile), filepath.Join(planDir, queue.PlanFile)))
	run := artifactRun(t, map[string]string{
		queue.PlanArtifact:                planDir,
		queue.VerdictArtifactPrefix + "1": filepath.Join(dir, "1"),
	})
	f := newQueueFixture(t, "", run)
	f.vcs.EXPECT().Checkouts(mock.Anything, f.root).Return(nil, nil)
	f.vcs.EXPECT().RemoteURL(mock.Anything, f.root, "origin").Return("", nil)
	dryRun(t)
	out, err := f.run(t, "", "apply", "--provider", "local.buzz", "--base", "main", "--workflow", queueWorkflow, "--inspector", "true", "--interval", "10ms", "run:acme/widgets/runs/7")
	require.NoError(t, err)
	assert.Contains(t, string(out), "dry run: would merge candidate cccccccccccc")
}

func TestQueueApplyFromARunThatPlannedNothingMergesNothing(t *testing.T) {
	f := newQueueFixture(t, "", artifactRun(t, nil))
	f.vcs.EXPECT().RemoteURL(mock.Anything, f.root, "origin").Return("", nil)
	out, err := f.run(t, "", "apply", "--provider", "local.buzz", "--base", "main", "--workflow", queueWorkflow, "--inspector", "true", "--interval", "10ms", "run:acme/widgets/runs/7")
	require.NoError(t, err)
	evs := queueEvents(t, out)
	require.Len(t, evs, 1)
	assert.Equal(t, queue.Event{
		Schema: queue.SchemaEvent,
		Time:   evs[0].Time, // stamped when emitted
		Kind:   queue.EventNotice,
		Reason: "run acme/widgets/runs/7 completed without a plan; nothing to apply",
	}, evs[0])
}

// A provider that cannot list artifacts is refused before anything is read, rather than
// following a run it can never see complete.
func TestQueueApplyFromARunNeedsAProviderThatListsArtifacts(t *testing.T) {
	f := newQueueFixture(t, "", "")
	src, err := os.ReadFile(f.provider)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(f.provider, []byte(strings.Split(string(src), "export fun list_artifacts")[0]), 0o644))
	_, err = f.run(t, "", "apply", "--provider", "local.buzz", "--base", "main", "--workflow", queueWorkflow, "run:acme/widgets/runs/7")
	require.ErrorContains(t, err, "does not export list_artifacts, which reading run:acme/widgets/runs/7 needs")
}

// queueWorkflow is the definition a followed run must have run.
const queueWorkflow = ".github/workflows/queue.yaml"

// Apply's base is its own, never the plan's, and a run is followed only against the
// definition it must have run; neither has a default, and a directory, the caller's own,
// takes no definition.
func TestQueueApplyRequiresItsBaseAndARunsDefinition(t *testing.T) {
	f := newQueueFixture(t, "", "")
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"no base":                   {[]string{"--provider", "local.buzz", "verdicts"}, "magus queue apply: --base is required"},
		"a run without a workflow":  {[]string{"--provider", "local.buzz", "--base", "main", "run:acme/widgets/runs/7"}, "a run: source needs --workflow"},
		"a directory with workflow": {[]string{"--provider", "local.buzz", "--base", "main", "--workflow", queueWorkflow, "verdicts"}, "--workflow has no effect on a directory source"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f.run(t, "", append([]string{"apply"}, tc.args...)...)
			require.Equal(t, exit.Usage, exit.Code(err))
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

// A run the base's own queue workflow did not make is refused before anything of it is
// downloaded: here a pull request's run of the same file.
func TestQueueApplyRefusesARunAPullRequestStarted(t *testing.T) {
	f := newQueueFixture(t, "", artifactRun(t, nil))
	src, err := os.ReadFile(f.provider)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(f.provider, []byte(strings.Replace(string(src), `"event": "push", "branchEvent": true`, `"event": "pull_request", "branchEvent": false`, 1)), 0o644))
	f.vcs.EXPECT().RemoteURL(mock.Anything, f.root, "origin").Return("", nil)
	_, err = f.run(t, "", "apply", "--provider", "local.buzz", "--base", "main", "--workflow", queueWorkflow, "--inspector", "true", "--once", "run:acme/widgets/runs/7")
	var diag *magustypes.DiagnosticError
	require.ErrorAs(t, err, &diag)
	assert.Equal(t, magustypes.QueueRunUntrusted, diag.Code)
}

// Without --inspector, plan asks the magus workspace at the checkout, loaded once in process.
func TestQueuePlanAsksTheMagusWorkspaceByDefault(t *testing.T) {
	changes := fmt.Sprintf("[{\"id\": \"1\", \"repo\": \"r\", \"head\": \"%s\", \"base\": \"main\", \"method\": \"squash\", \"fork\": false},\n\t             {\"id\": \"2\", \"repo\": \"r\", \"head\": \"%s\", \"base\": \"main\", \"method\": \"squash\", \"fork\": false}]", queueHead("1"), queueHead("2"))
	f := newQueueFixture(t, changes, "")
	for rel, body := range map[string]string{"magusfile.buzz": "", "app/magusfile.buzz": "", "lib/magusfile.buzz": "",
		"app/a.txt": "x\n", "lib/b.txt": "x\n"} {
		f.Write(rel, body)
	}
	paths := map[string]string{queueHead("1"): "app/a.txt", queueHead("2"): "lib/b.txt"}
	f.vcs.EXPECT().RemoteURL(mock.Anything, f.root, "origin").Return("https://example.invalid/r.git", nil)
	f.vcs.EXPECT().FetchRef(mock.Anything, f.root, "origin", "refs/heads/main").Return(queueBase, nil)
	f.vcs.EXPECT().FindCommit(mock.Anything, f.root, queueBase).Return(magustypes.Commit{ID: queueBase, Date: queueDate}, nil)
	for head, path := range paths {
		f.vcs.EXPECT().FetchCommit(mock.Anything, f.root, "origin", head).Return(nil)
		f.vcs.EXPECT().RangeCommits(mock.Anything, f.root, queueBase, head, []string(nil)).Return([]magustypes.Commit{{ID: head, Parents: []string{queueBase}}}, nil)
		f.vcs.EXPECT().FindCommit(mock.Anything, f.root, head).Return(magustypes.Commit{ID: head, Parents: []string{queueBase}, Date: queueDate}, nil)
		f.vcs.EXPECT().IsAncestor(mock.Anything, f.root, head, queueBase).Return(false, nil)
		f.vcs.EXPECT().RangeFiles(mock.Anything, f.root, queueBase, head, []string(nil)).Return([]string{path}, nil)
		f.vcs.EXPECT().MergeTrees(mock.Anything, f.root, magustypes.TreeMerge{Ours: queueBase, Theirs: head}).Return(magustypes.TreeMergeResult{Tree: "t"}, nil)
	}
	listed, err := f.run(t, "", "ls", "--provider", "local.buzz", "--base", "main")
	require.NoError(t, err)
	out, err := f.run(t, string(listed), "plan", "--provider", "local.buzz", "--out", "plan.json")
	require.NoError(t, err)
	var parts [][]string
	for _, e := range queueEvents(t, out) {
		if e.Kind == queue.EventPartition {
			parts = append(parts, e.Changes)
		}
	}
	assert.Equal(t, [][]string{{"1"}, {"2"}}, parts, "app and lib are disjoint projects")
	pl, err := queue.ReadPlanFile(filepath.Join(f.root, "plan.json"))
	require.NoError(t, err)
	assert.Equal(t, []string{"app"}, pl.Partitions[0][0].Affected)
}

// workflowStep is what the gate tests read of a workflow step.
type workflowStep struct {
	Name string            `yaml:"name"`
	Uses string            `yaml:"uses"`
	Run  string            `yaml:"run"`
	If   string            `yaml:"if"`
	Env  map[string]string `yaml:"env"`
	With map[string]string `yaml:"with"`
}

// workflowJob reads job's steps from the workflow file at path under the repository root.
func workflowJob(t *testing.T, path, job string) []workflowStep {
	t.Helper()
	var wf struct {
		Jobs map[string]struct {
			Steps []workflowStep `yaml:"steps"`
		} `yaml:"jobs"`
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", path))
	require.NoError(t, err)
	require.NoError(t, yaml.Unmarshal(raw, &wf))
	require.Contains(t, wf.Jobs, job, path)
	return wf.Jobs[job].Steps
}

// A fresh main push invalidates validation's base. Dispatches and reruns leave
// validation running, and apply finishes following its existing verdicts.
func TestQueueCancellationOnlySupersedesValidationOnTheFirstMainPush(t *testing.T) {
	for _, tc := range []struct {
		path   string
		cancel string
	}{
		{queueWorkflow, "${{ github.event_name == 'push' && github.ref == 'refs/heads/main' && github.run_attempt == '1' && github.actor != 'magus-queue[bot]' }}"},
		{".github/workflows/queue-apply.yaml", "false"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			var wf struct {
				Concurrency map[string]string `yaml:"concurrency"`
			}
			raw, err := os.ReadFile(filepath.Join("..", "..", tc.path))
			require.NoError(t, err)
			require.NoError(t, yaml.Unmarshal(raw, &wf))
			group := wf.Concurrency["group"]
			require.NotEmpty(t, group)
			if tc.path == queueWorkflow {
				group = "queue-validate"
			}
			assert.Equal(t, map[string]string{"group": group, "cancel-in-progress": tc.cancel}, wf.Concurrency)
		})
	}
}

// ciShardBoxes are the argvs, expressions dropped, and steps of every command ci.yaml's
// shards run in a `queue gate` box, in step order.
func ciShardBoxes(t *testing.T) ([][]string, []workflowStep) {
	t.Helper()
	var argvs [][]string
	var steps []workflowStep
	for _, s := range workflowJob(t, ".github/workflows/ci.yaml", "stage-1") {
		if s.Uses == "./.github/actions/magus" && strings.HasPrefix(s.With["command"], "queue gate ") {
			command := regexp.MustCompile(`\$\{\{[^}]*\}\}`).ReplaceAllString(s.With["command"], "")
			argv, err := queue.ParseCommand("command", command)
			require.NoError(t, err, s.Name)
			argvs = append(argvs, argv)
			steps = append(steps, s)
		}
	}
	return argvs, steps
}

// ciShardGate is the argv ci.yaml's shards gate with, expressions dropped, and the step
// running it: the box that runs `magus run ci`.
func ciShardGate(t *testing.T) ([]string, workflowStep) {
	t.Helper()
	argvs, steps := ciShardBoxes(t)
	for i, argv := range argvs {
		if gatesCI(argv) {
			return argv, steps[i]
		}
	}
	require.FailNow(t, "ci.yaml's shards gate with no `queue gate -- magus run ci`")
	return nil, workflowStep{}
}

// gatesCI reports whether argv is a box running `magus run ci`. A shard runs other
// targets in boxes before it, such as the root install.
func gatesCI(argv []string) bool {
	sep := slices.Index(argv, "--")
	if sep < 0 || len(argv) < sep+4 || !slices.Equal(argv[sep+1:sep+3], []string{"magus", "run"}) {
		return false
	}
	target, err := magustypes.ParseTarget(argv[sep+3])
	return err == nil && target.Name == magustypes.TargetCI
}

// A green shard must mean a green queue gate, so the shards gate through the verb and
// code path validate uses, in its mode, under queue.yaml's TMPDIR and mise trust, from a
// checkout made as validate's, and what they pass in cannot move the box.
func TestCIShardsGateInTheBoxTheQueueGatesACandidateIn(t *testing.T) {
	argv, step := ciShardGate(t)
	sep := slices.Index(argv, "--")
	require.Positive(t, sep, "the gate command follows --: %v", argv)
	flags, gate := argv[2:sep], argv[sep+1:]

	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "actions", "queue", "merge-queue.buzz"))
	require.NoError(t, err)
	m := regexp.MustCompile(`final SANDBOX = "([^"]+)";`).FindSubmatch(raw)
	require.NotNil(t, m, ".github/actions/queue/merge-queue.buzz declares no SANDBOX")
	assert.Contains(t, flags, string(m[1]), "the shards gate in the queue's sandbox mode")

	require.GreaterOrEqual(t, len(gate), 2)
	assert.Equal(t, []string{"magus", "run"}, gate[:2])
	target, err := magustypes.ParseTarget(gate[2])
	require.NoError(t, err)
	assert.Equal(t, magustypes.TargetCI, target.Name)

	var validate workflowStep
	for _, s := range workflowJob(t, ".github/workflows/queue.yaml", "validate") {
		if strings.Contains(s.Run, "merge-queue.buzz -- validate") {
			validate = s
		}
	}
	require.NotEmpty(t, validate.Run, "queue.yaml runs no validate step")
	assert.Equal(t, "${{ matrix.change }}", validate.Env["CHANGE"])
	assert.Contains(t, validate.Run, `validate --change "$CHANGE"`)
	assert.Contains(t, validate.Run, "::stop-commands::")
	assert.Contains(t, validate.Run, "trap ")
	for _, name := range []string{"TMPDIR", "MISE_TRUSTED_CONFIG_PATHS"} {
		assert.Equal(t, validate.Env[name], step.Env[name], "%s differs from queue.yaml's validate", name)
	}
	// The box reads the repository's .git/config and every file it includes. A checkout
	// that persists its credential includes one under runner.temp, outside the box, which
	// the sandbox denies and git reads as a bad config line: every git status fails.
	checkout := func(path, job string) map[string]string {
		for _, s := range workflowJob(t, path, job) {
			if strings.HasPrefix(s.Uses, "actions/checkout@") {
				with := maps.Clone(s.With)
				delete(with, "ref")
				return with
			}
		}
		require.FailNow(t, "no checkout", "%s %s", path, job)
		return nil
	}
	assert.Equal(t, checkout(".github/workflows/queue.yaml", "validate"), checkout(".github/workflows/ci.yaml", "stage-1"),
		"the shards check out as validate does, the ref aside")

	cache := flags[slices.Index(flags, "--cache")+1]
	assert.Equal(t, ".magus", cache)
	setup, err := os.ReadFile(filepath.Join("..", "..", ".github", "actions", "setup-magus", "action.yml"))
	require.NoError(t, err)
	assert.Contains(t, string(setup), fmt.Sprintf("MAGUS_HISTORY_PATH=$GITHUB_WORKSPACE/%s/", cache), "the gate writes its history where --cache lets it")

	cfg, err := config.LoadFile(filepath.Join("..", "..", "magus.yaml"), false)
	require.NoError(t, err)
	names := strings.Split(flags[slices.Index(flags, "--env")+1], ",")
	_, err = queue.HookEnv{Sandbox: cfg.Sandbox}.Pass(names)
	require.NoError(t, err, "nothing ci.yaml passes moves the box")
}

// The gate builds with the spells' caches CI carries: restored before it and saved after
// it in boxes of the gate's own --cache. The save runs on main alone, red or green but
// never cancelled. It runs from the shard holding the root module, so nothing a pull
// request's code writes is ever signed.
func TestCIShardsCarryTheSpellsCachesTheGateBuildsWith(t *testing.T) {
	flag := func(argv []string, name string) string {
		i := slices.Index(argv, name)
		require.Positive(t, i, "%v has no %s", argv, name)
		return argv[i+1]
	}
	argvs, steps := ciShardBoxes(t)
	at := map[string]int{}
	for i, argv := range argvs {
		sep := slices.Index(argv, "--")
		require.Positive(t, sep, "%v", argv)
		switch strings.Join(argv[sep+1:], " ") {
		case "magus config cache import --remote":
			at["restore"] = i
		case "magus config cache export --remote":
			at["save"] = i
		}
		if _, seen := at["gate"]; !seen && gatesCI(argv) {
			at["gate"] = i
		}
	}
	require.Len(t, at, 3, "ci.yaml's shards restore and save the spells' caches around the gate, each in a box")
	assert.Less(t, at["restore"], at["gate"])
	assert.Less(t, at["gate"], at["save"])

	gate, gateStep := argvs[at["gate"]], steps[at["gate"]]
	cfg, err := config.LoadFile(filepath.Join("..", "..", "magus.yaml"), false)
	require.NoError(t, err)
	for _, name := range []string{"restore", "save"} {
		argv, step := argvs[at[name]], steps[at[name]]
		assert.Equal(t, flag(gate, "--cache"), flag(argv, "--cache"), "%s keeps the caches where the gate builds with them", name)
		assert.Equal(t, slices.Contains(gate, "--sandbox=required"), slices.Contains(argv, "--sandbox=required"), name)
		for _, v := range []string{"TMPDIR", "MISE_TRUSTED_CONFIG_PATHS"} {
			assert.Equal(t, gateStep.Env[v], step.Env[v], "%s: %s differs from the gate's", name, v)
		}
		_, err := queue.HookEnv{Sandbox: cfg.Sandbox}.Pass(strings.Split(flag(argv, "--env"), ","))
		require.NoError(t, err, "nothing %s passes moves the box", name)
	}

	restore, save := steps[at["restore"]], steps[at["save"]]
	assert.Empty(t, restore.If, "every shard restores: a bundle is verified before a byte of it is placed")
	assert.NotContains(t, flag(argvs[at["restore"]], "--env"), "MAGUS_CACHE_SIGNING_KEY", "a restore signs nothing")
	assert.True(t, strings.HasPrefix(save.If, "(success() || failure()) && "), save.If)
	for _, cond := range []string{"github.event_name != 'pull_request'", "github.ref == 'refs/heads/main'", "contains(format(' {0} ', matrix.duties), ' cache-export ')"} {
		assert.Contains(t, save.If, cond)
	}
	assert.Contains(t, flag(argvs[at["save"]], "--env"), "MAGUS_CACHE_SIGNING_KEY", "the save signs what it stores")

	// Every other step of the job (third-party actions, the unboxed describe and notes
	// verify steps, and the restore box above) must never see the raw key: only the gate
	// and save steps that the --env allowlists above hand it into their own sandbox.
	for _, s := range workflowJob(t, ".github/workflows/ci.yaml", "stage-1") {
		_, carries := s.Env["MAGUS_CACHE_SIGNING_KEY"]
		assert.Equal(t, s.Name == gateStep.Name || s.Name == save.Name, carries, s.Name)
	}
}

// Moving a shard's gate into the queue's box must not move a cache key: main's shards
// store the remote tier inside the box and a pull request or the queue replays it from
// another box, a laptop from none. The box's home, temporary directory, XDG directories,
// the spells' caches under --cache, toolchain pin and sandbox mode, and the checkout's
// own location, key no step.
func TestTheBoxKeysNoStep(t *testing.T) {
	argv, _ := ciShardGate(t)
	gate := argv[slices.Index(argv, "--")+1:]
	cfg, err := config.LoadFile(filepath.Join("..", "..", "magus.yaml"), false)
	require.NoError(t, err)
	target, err := magustypes.ParseTarget(gate[2])
	require.NoError(t, err)
	charms := magus.CharmsForCI(withDefaultCharms(target.Charms, cfg.DefaultCharms, slices.Contains(gate, "--no-default-charms")))

	root, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)
	// The test process is isolated from the runner's trust list, but the version
	// probe must still resolve tools pinned by this checkout's mise.toml.
	t.Setenv("MISE_TRUSTED_CONFIG_PATHS", root)
	t.Setenv("MISE_SAFE", "1")
	// The version probe runs go under the box's HOME; go's telemetry sidecar would outlive
	// it and race the TempDir cleanup (see testkit's goEnv).
	t.Setenv("TEST_TELEMETRY_DIR", filepath.Join(os.DevNull, "telemetry"))
	t.Setenv("MAGUS_CACHE_DIR", t.TempDir())
	t.Setenv("MAGUS_CACHE_REMOTE_TRUSTED_KEYS", "")
	const project = "libs/diagnostics"
	targets := []string{"ci", "test"}
	type keyed struct {
		key   string
		lines []string
	}
	keyAll := func() []keyed {
		w, err := magus.Open(t.Context(), root, magus.WithEnv(os.Environ()), magus.WithSpawnRule(tier.Ceiling))
		require.NoError(t, err)
		defer func() { _ = w.Close() }()
		var out []keyed
		for _, target := range targets {
			key, lines, err := w.ComputeTargetKey(testkit.WithEnvResolver(t.Context()), project, target, charms)
			require.NoError(t, err)
			out = append(out, keyed{key, lines})
		}
		return out
	}
	runner := keyAll()

	box := t.TempDir()
	home := filepath.Join(box, "home")
	for name, value := range map[string]string{
		"HOME":            home,
		"XDG_CACHE_HOME":  filepath.Join(home, ".cache"),
		"XDG_CONFIG_HOME": filepath.Join(home, ".config"),
		"XDG_DATA_HOME":   filepath.Join(home, ".local", "share"),
		"TMPDIR":          filepath.Join(box, "tmp"),
		"GOTOOLCHAIN":     "local",
		// Where --cache keeps the go spell's caches, outside the box itself.
		"GOCACHE":    filepath.Join(box, "cache", "spell-caches", "go", "GOCACHE"),
		"GOMODCACHE": filepath.Join(box, "cache", "spell-caches", "go", "GOMODCACHE"),
		// required where the kernel has landlock; best-effort keys the same wherever it runs.
		"MAGUS_SANDBOX": string(magustypes.SandboxModeBestEffort),
	} {
		t.Setenv(name, value)
	}
	boxed := keyAll()

	for i, target := range targets {
		if assert.Equal(t, runner[i].lines, boxed[i].lines, "%s:%s keys differently in the box", project, target) {
			assert.Equal(t, runner[i].key, boxed[i].key)
		}
		for _, line := range boxed[i].lines {
			assert.NotContains(t, line, root, "%s:%s keys the checkout's location", project, target)
			assert.NotContains(t, line, box, "%s:%s keys the box", project, target)
		}
	}
}
