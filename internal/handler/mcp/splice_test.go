package mcp

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egladman/magus"
	"github.com/egladman/magus/internal/auth"
	"github.com/egladman/magus/internal/fixture"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/sandbox"
	"github.com/egladman/magus/libs/codec/json"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/std"
	"github.com/egladman/magus/types"

	mcplib "github.com/mark3labs/mcp-go/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// spliceReply is the part of a splice reply these tests read back off the wire.
type spliceReply struct {
	Plan struct {
		Files   []types.EditedFile `json:"files"`
		Refused []types.Refusal    `json:"refused"`
	} `json:"plan"`
	Applied   *types.Result[types.Applied] `json:"applied"`
	Placement []string                     `json:"placement"`
}

func TestSpliceToolAppliesExistingBlockDocument(t *testing.T) {
	m := fixtureMagus(t)
	path := filepath.Join(m.Root(), "file.txt")
	require.NoError(t, os.WriteFile(path, []byte("before\n"), 0o644))
	tool := &spliceTool{workspace: m}
	assert.Equal(t, hint.ToolSplice.String(), tool.Name())
	doc := "## file.txt\n```old\nbefore\n```\n```new\nafter\n```\n"

	preview, err := tool.Invoke(context.Background(), spell.InvokeRequest{Params: map[string]any{"document": doc}})
	require.NoError(t, err)
	assert.Equal(t, "before\n", readSpliceFile(t, path), "a plan does not write")
	assert.Empty(t, preview.Data.(spliceResponse).Placement)
	files := preview.Data.(spliceResponse).Plan.Files
	require.Len(t, files, 1)
	assert.Equal(t, "file.txt", files[0].Path)

	result, err := tool.Invoke(context.Background(), spell.InvokeRequest{Params: map[string]any{"document": doc, "apply": true}})
	require.NoError(t, err)
	assert.Equal(t, "after\n", readSpliceFile(t, path))
	require.NotNil(t, result.Data.(spliceResponse).Applied)
	assert.True(t, result.Data.(spliceResponse).Applied.IsOk())
}

func TestSplicePublicProtocolCreatesAndGradesNewContent(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "magus.yaml"), []byte("sandbox:\n  mode: off\n"), 0o644))
	const manifest = `import "magus";
export fun generate(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["GEN.md"]);
}
`
	require.NoError(t, os.WriteFile(filepath.Join(root, "magusfile.buzz"), []byte(manifest), 0o644))
	m, openErr := magus.Open(t.Context(), root, magus.WithSpawnRule(tier.Ceiling))
	require.NoError(t, openErr)
	t.Cleanup(func() { _ = m.Close() })
	tool := &spliceTool{workspace: m}
	handler := authorize(declaredParams(descriptor(t, hint.ToolSplice), adapt(tool)))
	ctx := recorder.ContextWithCredential(bgCtx(), auth.CredentialStdio())
	graph := knowledge.NewGraph()
	for _, name := range []string{"example.other", "contract.arbitrary"} {
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte("example\n"), 0o644))
		graph.AddNode(types.KnowledgeNode{ID: "file:" + name, Kind: types.KindFile})
	}
	graph.AddEdge(types.KnowledgeEdge{Source: "file:contract.arbitrary", Target: "file:example.other", Relation: types.RelationSplits, Attrs: map[string]string{"class": "test"}})
	require.NoError(t, knowledge.WriteGuardIndex(m.CacheDir(), root, graph, false, knowledge.GuardCheckout{}))
	path := filepath.Join(m.Root(), "new.txt")
	doc := "## new.txt\n```create\nhello\n```\n"
	for _, protected := range []struct{ path, reason string }{{"GEN.md", "declared output"}, {".envrc", "fs write denied"}} {
		protectedDoc := fmt.Sprintf("## %s\n```create\nhello\n```\n", protected.path)
		for _, apply := range []bool{false, true} {
			reply, err := handler(ctx, callRequest(tool.Name(), map[string]any{"document": protectedDoc, "apply": apply}))
			require.NoError(t, err)
			data, err := json.Marshal(reply.StructuredContent)
			require.NoError(t, err)
			var response spliceReply
			require.NoError(t, json.Unmarshal(data, &response))
			require.Len(t, response.Plan.Refused, 1)
			require.Contains(t, response.Plan.Refused[0].Reason, protected.reason)
			assert.Empty(t, response.Placement)
			require.NoFileExists(t, filepath.Join(root, protected.path))
		}
	}
	judge := std.WithEditJudge(ctx, std.EditJudge{
		Covers: func(context.Context, string) bool { return true },
		Grade: func(_ context.Context, _ string, before, after []byte) error {
			require.Empty(t, before)
			require.Equal(t, "hello\n", string(after))
			return fmt.Errorf("refused new content")
		},
	})
	for _, apply := range []bool{false, true} {
		reply, err := handler(judge, callRequest(tool.Name(), map[string]any{"document": doc, "apply": apply}))
		require.NoError(t, err)
		data, err := json.Marshal(reply.StructuredContent)
		require.NoError(t, err)
		var response spliceReply
		require.NoError(t, json.Unmarshal(data, &response))
		require.Len(t, response.Plan.Refused, 1)
		require.Contains(t, response.Plan.Refused[0].Reason, "refused new content")
		require.NoFileExists(t, path)
	}
	for _, apply := range []bool{false, true} {
		reply, err := handler(ctx, callRequest(tool.Name(), map[string]any{"document": doc, "apply": apply}))
		require.NoError(t, err)
		require.False(t, reply.IsError, reply.Content)
		data, err := json.Marshal(reply.StructuredContent)
		require.NoError(t, err)
		var response spliceReply
		require.NoError(t, json.Unmarshal(data, &response))
		require.Len(t, response.Placement, 1)
		assert.Contains(t, response.Placement[0], "example.other")
		assert.Contains(t, response.Placement[0], "contract.arbitrary")
		if apply {
			require.Equal(t, "hello\n", readSpliceFile(t, path))
		} else {
			require.NoFileExists(t, path)
		}
	}
}

// A server opened before the break grades each call by the rules on disk, and knows the
// declared outputs it opened with.
func TestSpliceOnAServerOpenedBeforeTheBreakWritesOnlyTheFix(t *testing.T) {
	const (
		loads  = "import \"magus\";\nmagus\\project({\"outputs\": [\"GEN.md\"]});\nmagus\\guard.write(fun (req: WriteRequest) > GuardVerdict { return magus\\guard.defer(); });\n"
		broken = "import \"magus\";\nmagus\\project({\"outputs\": [\"GEN.md\"]});\nmagus\\guard.write(fun (req: WriteRequest) > GuardVerdict { nope(); return magus\\guard.defer(); });\n"
	)
	testkit.Isolate(t)
	repo := testkit.NewRepository(t, map[string]string{"magus.yaml": "{}\n", "magusfile.buzz": loads, "notes.txt": "before\n", "GEN.md": "generated\n"})
	m, err := magus.Open(testkit.WithEnvResolver(t.Context()), repo.Root(), magus.WithSpawnRule(tier.Ceiling))
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Close() })
	tool := &spliceTool{workspace: m}
	handler := authorize(declaredParams(descriptor(t, hint.ToolSplice), adapt(tool)))
	ctx := recorder.ContextWithCredential(testkit.WithEnvResolver(t.Context()), auth.CredentialStdio())
	apply := func(file, old, new string) string {
		doc := fmt.Sprintf("## %s\n```old\n%s\n```\n```new\n%s\n```\n", file, old, new)
		result, err := handler(ctx, callRequest(tool.Name(), map[string]any{"document": doc, "apply": true}))
		require.NoError(t, err)
		data, err := json.Marshal(result.StructuredContent)
		require.NoError(t, err)
		return string(data)
	}

	repo.Write("magusfile.buzz", broken)
	const fix = "only the files its load reads can be written; fix this first, with splice: magusfile.buzz:3: undefined: nope"
	assert.Contains(t, apply("notes.txt", "before", "after"), fix)
	assert.Contains(t, apply("GEN.md", "generated", "by hand"), fix)
	assert.Equal(t, "before\n", readSpliceFile(t, repo.Path("notes.txt")))

	_, rule, _ := strings.Cut(strings.TrimSpace(broken), "]});\n")
	apply("magusfile.buzz", rule, strings.Replace(rule, "nope(); ", "", 1))
	assert.Equal(t, loads, readSpliceFile(t, repo.Path("magusfile.buzz")))
	apply("notes.txt", "before", "after")
	assert.Equal(t, "after\n", readSpliceFile(t, repo.Path("notes.txt")))

	// A break outside the rules leaves them loaded, so this server grades as it did.
	repo.Write("magusfile.buzz", loads+"nope();\n")
	apply("notes.txt", "after", "again")
	assert.Equal(t, "again\n", readSpliceFile(t, repo.Path("notes.txt")))
	assert.Contains(t, apply("GEN.md", "generated", "by hand"), "a declared output of")
	assert.Equal(t, "generated\n", readSpliceFile(t, repo.Path("GEN.md")))
}

// brokenRulelessSplice opens a server on a workspace with its own ./magus and no guard rule,
// and returns the tool's apply.
func brokenRulelessSplice(t *testing.T) (*testkit.Repo, func(file, old, new string) string) {
	t.Helper()
	testkit.Isolate(t)
	repo := testkit.NewRepository(t, map[string]string{"magus.yaml": "{}\n", "magusfile.buzz": rulelessMagusfile, "notes.txt": "before\n", "magus": "#!/bin/sh\n"})
	m, err := magus.Open(testkit.WithEnvResolver(t.Context()), repo.Root(), magus.WithSpawnRule(tier.Ceiling))
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Close() })
	tool := &spliceTool{workspace: m}
	handler := authorize(declaredParams(descriptor(t, hint.ToolSplice), adapt(tool)))
	ctx := recorder.ContextWithCredential(testkit.WithEnvResolver(t.Context()), auth.CredentialStdio())
	return repo, func(file, old, new string) string {
		doc := fmt.Sprintf("## %s\n```old\n%s\n```\n```new\n%s\n```\n", file, old, new)
		result, err := handler(ctx, callRequest(tool.Name(), map[string]any{"document": doc, "apply": true}))
		require.NoError(t, err)
		data, err := json.Marshal(result.StructuredContent)
		require.NoError(t, err)
		return string(data)
	}
}

const (
	rulelessMagusfile = "import \"magus\";\n"
	uncommittedRule   = "magus\\guard.write(fun (req: WriteRequest) > GuardVerdict { return magus\\guard.defer(); });"
)

func TestSpliceFixesABrokenWorkspaceWithNoRules(t *testing.T) {
	repo, apply := brokenRulelessSplice(t)
	apply("notes.txt", "before", "after")
	repo.Write("magusfile.buzz", rulelessMagusfile+"nope();\n")
	apply("magusfile.buzz", "nope();", "")
	assert.NotContains(t, readSpliceFile(t, repo.Path("magusfile.buzz")), "nope")
}

func TestSpliceRefusesABrokenWorkspaceWithNoRecord(t *testing.T) {
	repo, apply := brokenRulelessSplice(t)
	repo.Write("magusfile.buzz", rulelessMagusfile+"nope();\n")
	assert.Contains(t, apply("magusfile.buzz", "nope();", ""), "policy-unloaded")
	assert.Contains(t, readSpliceFile(t, repo.Path("magusfile.buzz")), "nope")
}

func TestSpliceShedsNoUncommittedRule(t *testing.T) {
	repo, apply := brokenRulelessSplice(t)
	apply("notes.txt", "before", "after")
	repo.Write("magusfile.buzz", fmt.Sprintf("%s%s\n", rulelessMagusfile, uncommittedRule))
	apply("notes.txt", "after", "again")
	broken := strings.Replace(uncommittedRule, "{ return", "{ nope(); return", 1)
	repo.Write("magusfile.buzz", fmt.Sprintf("%s%s\n", rulelessMagusfile, broken))

	assert.Contains(t, apply("magusfile.buzz", broken, ""), "policy-unloaded")
	assert.Contains(t, readSpliceFile(t, repo.Path("magusfile.buzz")), "nope")
}

func TestSpliceRefusesTheGuardsRecords(t *testing.T) {
	repo, apply := brokenRulelessSplice(t)
	apply("notes.txt", "before", "after")
	record := repo.Path(".magus/guard-policy.jsonl")
	before := readSpliceFile(t, record)
	for _, magusfile := range []string{rulelessMagusfile, rulelessMagusfile + "nope();\n"} {
		repo.Write("magusfile.buzz", magusfile)
		assert.Contains(t, apply(".magus/guard-policy.jsonl", strings.TrimSpace(before), "{}"), "cache-dir-write")
		assert.Equal(t, before, readSpliceFile(t, record))
	}
}

func TestSplicePublicProtocolPlansAndApplies(t *testing.T) {
	m := fixtureMagus(t)
	path := filepath.Join(m.Root(), "file.txt")
	require.NoError(t, os.WriteFile(path, []byte("before\n"), 0o644))
	tool := &spliceTool{workspace: m}
	handler := authorize(declaredParams(descriptor(t, hint.ToolSplice), adapt(tool)))
	ctx := recorder.ContextWithCredential(bgCtx(), auth.CredentialStdio())
	doc := "## file.txt\n```old\nbefore\n```\n```new\nafter\n```\n"

	preview, err := handler(ctx, callRequest(tool.Name(), map[string]any{"document": doc}))
	require.NoError(t, err)
	require.False(t, preview.IsError, preview.Content)
	assert.NotEmpty(t, preview.StructuredContent)
	assert.Equal(t, "before\n", readSpliceFile(t, path))

	judged := std.WithEditJudge(ctx, std.EditJudge{
		Covers: func(context.Context, string) bool { return true },
		Grade: func(context.Context, string, []byte, []byte) error {
			return fmt.Errorf("caller refused file.txt")
		},
	})
	refused, err := handler(judged, callRequest(tool.Name(), map[string]any{"document": doc, "apply": true}))
	require.NoError(t, err)
	require.False(t, refused.IsError, refused.Content)
	data, err := json.Marshal(refused.StructuredContent)
	require.NoError(t, err)
	var response spliceReply
	require.NoError(t, json.Unmarshal(data, &response))
	require.Len(t, response.Plan.Refused, 1)
	assert.Contains(t, response.Plan.Refused[0].Reason, "caller refused file.txt")
	assert.Equal(t, "before\n", readSpliceFile(t, path))

	result, err := handler(ctx, callRequest(tool.Name(), map[string]any{"document": doc, "apply": true}))
	require.NoError(t, err)
	require.False(t, result.IsError, result.Content)
	assert.Equal(t, "after\n", readSpliceFile(t, path))
}

func TestSplicePublicProtocolPreservesCallerPolicy(t *testing.T) {
	for _, mode := range []string{"off", "best-effort"} {
		t.Run(mode, func(t *testing.T) { testSpliceCallerPolicy(t, mode) })
	}
}

func testSpliceCallerPolicy(t *testing.T, mode string) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := testkit.NewRepository(t, map[string]string{
		"magusfile.buzz": "",
		"magus.yaml":     fmt.Sprintf("sandbox:\n  mode: %s\n", mode),
		"pkg/file.other": "existing\n",
	})
	m, err := magus.Open(testkit.WithEnvResolver(t.Context()), repo.Root(), magus.WithSpawnRule(tier.Ceiling))
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Close() })
	path := filepath.Join(m.Root(), "file.txt")
	require.NoError(t, os.WriteFile(path, []byte("before\n"), 0o644))
	store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: m.CacheDir(), Root: m.Root()})
	const lease = "fleet/client"
	_, err = store.Update(t.Context(), lease, func(row *jobtypes.Job) {
		*row = jobtypes.Job{
			ID: lease, Parent: "fleet/root", State: jobtypes.StateRunning,
			Checkpoint: repo.Head(), ReportedBase: repo.Head(), BaseVerdict: jobtypes.BaseMatch, Registered: 1,
			Paths: jobtypes.Paths{Write: []string{"file.txt", "pkg/assigned.other"}},
		}
	})
	require.NoError(t, err)
	tool := &spliceTool{workspace: m, jobs: store}
	worker := withCallerLease(recorder.ContextWithCredential(t.Context(), auth.CredentialSocketPeer()), lease)
	preview, err := tool.Invoke(worker, spell.InvokeRequest{Params: map[string]any{"document": "## pkg/assigned.other\n```create\nhello\n```\n"}})
	require.NoError(t, err)
	require.Empty(t, preview.Data.(spliceResponse).Plan.Refused)
	require.Len(t, preview.Data.(spliceResponse).Plan.Files, 1)
	assert.Empty(t, preview.Data.(spliceResponse).Placement, "the assignment already covered this creation")
	handler := authorize(declaredParams(descriptor(t, hint.ToolSplice), adapt(tool)))
	doc := "## file.txt\n```old\nbefore\n```\n```new\nafter\n```\n"
	for _, read := range []bool{false, true} {
		policy := &sandbox.Policy{Workspace: m.Root(), FS: filesystem.Ruleset{Rules: []filesystem.Rule{{Path: path, Read: read}}}}
		ctx := withCallerLease(sandbox.WithPolicy(recorder.ContextWithCredential(t.Context(), auth.CredentialSocketPeer()), policy), lease)
		for _, apply := range []bool{false, true} {
			reply, err := handler(ctx, callRequest(tool.Name(), map[string]any{"document": doc, "apply": apply}))
			require.NoError(t, err)
			require.False(t, reply.IsError, reply.Content)
			data, err := json.Marshal(reply.StructuredContent)
			require.NoError(t, err)
			var response spliceReply
			require.NoError(t, json.Unmarshal(data, &response))
			require.NotEmpty(t, response.Plan.Refused)
			access := "read"
			if read {
				access = "write"
			}
			assert.Contains(t, response.Plan.Refused[0].Reason, fmt.Sprintf("fs %s denied", access))
			assert.Empty(t, response.Plan.Files)
			if apply {
				require.NotNil(t, response.Applied)
				assert.False(t, response.Applied.IsOk())
			}
			assert.Equal(t, "before\n", readSpliceFile(t, path))
		}
	}
}

// The caller's lease holds gone/ only to remove it, so the tool refuses an edit there.
func TestSpliceToolRefusesAnEditUnderTheLeasesRemoveEntry(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "magusfile.buzz"), nil, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "magus.yaml"), []byte("sandbox:\n  mode: off\n"), 0o644))
	m, err := magus.Open(t.Context(), root, magus.WithSpawnRule(tier.Ceiling))
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Close() })
	path := filepath.Join(m.Root(), "gone", "file.txt")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte("before\n"), 0o644))
	store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(t), CacheDir: m.CacheDir(), Root: m.Root()})
	const lease = "fleet/client"
	_, err = store.Update(t.Context(), lease, func(row *jobtypes.Job) {
		*row = jobtypes.Job{ID: lease, Parent: "fleet/root", State: jobtypes.StateRunning, Paths: jobtypes.Paths{Remove: []string{"gone"}}}
	})
	require.NoError(t, err)
	tool := &spliceTool{workspace: m, jobs: store}
	handler := authorize(declaredParams(descriptor(t, hint.ToolSplice), adapt(tool)))
	policy := &sandbox.Policy{Workspace: m.Root(), FS: filesystem.Ruleset{Rules: []filesystem.Rule{{Path: m.Root(), Read: true, Write: true}}}}
	ctx := withCallerLease(sandbox.WithPolicy(recorder.ContextWithCredential(t.Context(), auth.CredentialSocketPeer()), policy), lease)

	reply, err := handler(ctx, callRequest(tool.Name(), map[string]any{"document": "## gone/file.txt\n```old\nbefore\n```\n```new\nafter\n```\n", "apply": true}))

	require.NoError(t, err)
	require.False(t, reply.IsError, reply.Content)
	data, err := json.Marshal(reply.StructuredContent)
	require.NoError(t, err)
	var response spliceReply
	require.NoError(t, json.Unmarshal(data, &response))
	require.NotEmpty(t, response.Plan.Refused)
	assert.Contains(t, response.Plan.Refused[0].Reason, "held for removal: move it out or remove it, or claim it under write")
	assert.Equal(t, "before\n", readSpliceFile(t, path))
}

func TestSpliceToolHonorsCanceledContext(t *testing.T) {
	m := fixtureMagus(t)
	tool := &spliceTool{workspace: m}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := tool.Invoke(ctx, spell.InvokeRequest{Params: map[string]any{"document": "", "apply": true}})
	require.ErrorIs(t, err, context.Canceled)
}

func TestSpliceToolReportsMalformedDocumentOnce(t *testing.T) {
	m := fixtureMagus(t)
	tool := &spliceTool{workspace: m}
	for _, apply := range []bool{false, true} {
		result, err := tool.Invoke(t.Context(), spell.InvokeRequest{Params: map[string]any{"document": "", "apply": apply}})
		require.NoError(t, err)
		response := result.Data.(spliceResponse)
		require.Len(t, response.Plan.Refused, 1)
		assert.Equal(t, "MCP splice", response.Plan.Refused[0].Path)
		if apply {
			require.NotNil(t, response.Applied)
			assert.False(t, response.Applied.IsOk())
		}
	}
}

func TestSpliceToolDeniesUnstampedHTTPApply(t *testing.T) {
	m := fixtureMagus(t)
	path := filepath.Join(m.Root(), "file.txt")
	require.NoError(t, os.WriteFile(path, []byte("before\n"), 0o644))
	tool := &spliceTool{workspace: m}
	doc := "## file.txt\n```old\nbefore\n```\n```new\nafter\n```\n"

	ctx := withCallerLease(context.Background(), "")
	result, err := tool.Invoke(ctx, spell.InvokeRequest{Params: map[string]any{"document": doc, "apply": true}})
	require.NoError(t, err)
	response := result.Data.(spliceResponse)
	require.NotNil(t, response.Applied)
	assert.False(t, response.Applied.IsOk(), "an HTTP caller without a lease cannot write")
	assert.Equal(t, "before\n", readSpliceFile(t, path))
}

func TestSpliceToolDeniesWorkspaceEscape(t *testing.T) {
	m := fixtureMagus(t)
	outside := filepath.Join(t.TempDir(), "outside.txt")
	require.NoError(t, os.WriteFile(outside, []byte("before\n"), 0o644))
	tool := &spliceTool{workspace: m}
	doc := fmt.Sprintf("## %s\n```old\nbefore\n```\n```new\nafter\n```\n", outside)

	result, err := tool.Invoke(context.Background(), spell.InvokeRequest{Params: map[string]any{"document": doc, "apply": true}})
	require.NoError(t, err)
	response := result.Data.(spliceResponse)
	require.NotNil(t, response.Applied)
	assert.False(t, response.Applied.IsOk(), "the policy bounds writes to the workspace")
	assert.Equal(t, "before\n", readSpliceFile(t, outside))
}

func TestSplicePublicProtocolRejectsUnknownParameter(t *testing.T) {
	m := fixtureMagus(t)
	tool := &spliceTool{workspace: m}
	desc := descriptor(t, hint.ToolSplice)
	handler := authorize(declaredParams(desc, adapt(tool)))
	ctx := recorder.ContextWithCredential(bgCtx(), auth.CredentialStdio())
	result, err := handler(ctx, callRequest(tool.Name(), map[string]any{"document": "", "surprise": true}))
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content[0].(mcplib.TextContent).Text, "unknown parameter")
}

func readSpliceFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(b)
}

// SpliceRemoveClaimSuite grades a lease's paths.remove with the workspace's own edit
// judge, which a stubbed one cannot stand in for.
type SpliceRemoveClaimSuite struct {
	suite.Suite
	root string
	tool *spliceTool
}

func TestSpliceRemoveClaimSuite(t *testing.T) { suite.Run(t, new(SpliceRemoveClaimSuite)) }

func (s *SpliceRemoveClaimSuite) SetupTest() {
	testkit.Isolate(s.T())
	root := s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(root, "magusfile.buzz"), nil, 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(root, "magus.yaml"), []byte("sandbox:\n  mode: off\n"), 0o644))
	m, err := magus.Open(s.T().Context(), root, magus.WithSpawnRule(tier.Ceiling))
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = m.Close() })
	s.root = m.Root()
	for _, rel := range []string{"gone/a.go", "gone/b.go", "theirs/c.go", "kept/d.go"} {
		s.Require().NoError(os.MkdirAll(filepath.Dir(s.abs(rel)), 0o755))
		s.Require().NoError(os.WriteFile(s.abs(rel), []byte("package p\n"), 0o644))
	}

	// A row's authority is the revision committed when it is forked, and the guard
	// refuses a row without one.
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "seed"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = s.root
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		s.Require().NoError(err, "%s", out)
	}
	store := jobs.NewStore(jobs.Location{StateBase: fixture.StateBase(s.T()), CacheDir: m.CacheDir(), Root: s.root})
	for _, row := range []jobtypes.Job{
		{ID: "fleet/w1", Paths: jobtypes.Paths{Write: []string{"kept/**"}, Remove: []string{"gone"}}},
		{ID: "fleet/w2", Paths: jobtypes.Paths{Remove: []string{"theirs"}}},
	} {
		row.Parent, row.State, row.Registered = "fleet/root", jobtypes.StateRunning, 1
		_, err = store.Update(s.T().Context(), row.ID, func(cur *jobtypes.Job) { *cur = row })
		s.Require().NoError(err)
	}
	s.tool = &spliceTool{workspace: m, jobs: store}
}

// scoped is the context the splice tool gives a caller holding fleet/w1.
func (s *SpliceRemoveClaimSuite) scoped() context.Context {
	caller := withCallerLease(recorder.ContextWithCredential(s.T().Context(), auth.CredentialSocketPeer()), "fleet/w1")
	ctx, err := s.tool.scopedContext(caller)
	s.Require().NoError(err)
	return ctx
}

func (s *SpliceRemoveClaimSuite) abs(rel string) string {
	return filepath.Join(s.root, filepath.FromSlash(rel))
}

func (s *SpliceRemoveClaimSuite) apply(change types.SpliceChange) {
	plan, err := std.SplicePlan(s.scoped(), []types.SpliceChange{change})
	s.Require().NoError(err)
	s.Require().Empty(plan.Refused)
	result, err := std.SpliceApply(s.scoped(), plan)
	s.Require().NoError(err)
	s.Require().True(result.IsOk(), "%+v", result.Error)
}

func (s *SpliceRemoveClaimSuite) refused(change types.SpliceChange) string {
	plan, err := std.SplicePlan(s.scoped(), []types.SpliceChange{change})
	s.Require().NoError(err)
	s.Require().Len(plan.Refused, 1)
	return plan.Refused[0].Reason
}

func (s *SpliceRemoveClaimSuite) TestASpliceRemovalIsAllowed() {
	s.apply(types.SpliceChange{Kind: types.ChangeRemove, Path: "gone/a.go"})

	s.NoFileExists(s.abs("gone/a.go"))
}

func (s *SpliceRemoveClaimSuite) TestASpliceMoveOutIsAllowed() {
	s.apply(types.SpliceChange{Kind: types.ChangeMove, Path: "gone/a.go", To: "kept/a.go"})

	s.NoFileExists(s.abs("gone/a.go"))
	s.FileExists(s.abs("kept/a.go"))
}

func (s *SpliceRemoveClaimSuite) TestTheFsWritersRemoveAndMoveOut() {
	s.Require().NoError(std.FsRemove(s.scoped(), s.abs("gone/a.go")))
	s.Require().NoError(std.FsRename(s.scoped(), s.abs("gone/b.go"), s.abs("kept/b.go")))
	s.Require().NoError(std.FsRemoveAll(s.scoped(), s.abs("gone")))

	s.NoDirExists(s.abs("gone"))
	s.FileExists(s.abs("kept/b.go"))
}

func (s *SpliceRemoveClaimSuite) TestAnEditIsRefused() {
	for _, replacement := range []string{"package q\n", ""} {
		reason := s.refused(types.SpliceChange{Kind: types.ChangeReplace, Path: "gone/a.go", Old: "package p\n", New: replacement, Count: types.ReplaceOnce, Syntax: types.MatchLiteral})

		s.Contains(reason, "held for removal: move it out or remove it, or claim it under write")
	}
	s.ErrorContains(std.FsAppendFile(s.scoped(), s.abs("gone/a.go"), "// more\n"), "held for removal")
	s.Equal("package p\n", readSpliceFile(s.T(), s.abs("gone/a.go")))
}

func (s *SpliceRemoveClaimSuite) TestANewFileIsRefused() {
	s.Contains(s.refused(types.SpliceChange{Kind: types.ChangeCreate, Path: "gone/new.go", New: "package p\n"}), "held for removal")
	s.Contains(s.refused(types.SpliceChange{Kind: types.ChangeMove, Path: "kept/d.go", To: "gone/d.go"}), "held for removal")
	s.ErrorContains(std.FsRename(s.scoped(), s.abs("kept/d.go"), s.abs("gone/d.go")), "held for removal")
	s.ErrorContains(std.FsAppendFile(s.scoped(), s.abs("gone/empty.go"), ""), "held for removal")

	s.NoFileExists(s.abs("gone/new.go"))
	s.NoFileExists(s.abs("gone/empty.go"))
	s.FileExists(s.abs("kept/d.go"))
}

func (s *SpliceRemoveClaimSuite) TestAnotherLeasesRemovePathIsRefused() {
	s.refused(types.SpliceChange{Kind: types.ChangeRemove, Path: "theirs/c.go"})
	s.refused(types.SpliceChange{Kind: types.ChangeMove, Path: "theirs/c.go", To: "kept/c.go"})
	s.Error(std.FsRemove(s.scoped(), s.abs("theirs/c.go")))

	s.FileExists(s.abs("theirs/c.go"))
}
