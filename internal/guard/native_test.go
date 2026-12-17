package guard

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

func TestNativeSearchLine(t *testing.T) {
	for _, tt := range []struct {
		input map[string]any
		want  string
	}{
		{map[string]any{"pattern": "HandleRequest"}, "rg -l -e HandleRequest"},
		{map[string]any{"pattern": "HandleRequest", "path": "internal", "output_mode": "content", "-i": true, "-A": 3.0}, "rg -n -i -A 3 -e HandleRequest internal"},
		{map[string]any{"pattern": `func \(s \*Store\) Get`, "glob": "*.go", "output_mode": "count"}, `rg -c -g '*.go' -e 'func \(s \*Store\) Get'`},
		{map[string]any{"pattern": "it's", "type": "go"}, `rg -l -t go -e 'it'\''s'`},
		{map[string]any{"pattern": "**/*.go"}, "find . -type f -name '*.go'"},
		{map[string]any{"pattern": "spells/**/spell.buzz", "path": "/w"}, "find /w/spells -type f -name spell.buzz"},
		{map[string]any{"pattern": "*.md", "path": "docs"}, "find docs -maxdepth 1 -type f -name '*.md'"},
		{map[string]any{"pattern": "internal/guard/*.go"}, "find internal/guard -maxdepth 1 -type f -name '*.go'"},
		{map[string]any{"pattern": "src/**/test/*.ts"}, "find . -path 'src/**/test/*.ts'"},
		// A regex using `.*` is a content search; a leading `*` is only ever a glob.
		{map[string]any{"pattern": "func.*Summary"}, "rg -l -e 'func.*Summary'"},
		{map[string]any{"content": "no pattern"}, ""},
	} {
		assert.Equal(t, tt.want, nativeSearchLine(tt.input), "%v", tt.input)
	}
}

// TestJudgeRoutesNativeSearchTools feeds the host's own content and file search tools
// through Judge as a PreToolUse payload arrives, and pins that each reaches the rule its
// shell spelling would.
func TestJudgeRoutesNativeSearchTools(t *testing.T) {
	testkit.Isolate(t)
	root := writeTree(t, map[string]string{
		"internal/api/handler.go":     "package api\n\nfunc HandleRequest() {}\n",
		"internal/api/gen/handler.go": "package gen\n",
	})
	deps := strict(testDependencies())
	deps.SymbolDefined = func(name string) (bool, bool) { return name == "HandleRequest", true }
	deps.GraphIDs = kindLookup(map[string][]string{types.KindFile: {"file:internal/api/handler.go", "file:internal/api/gen/handler.go"}})
	ctx := withSecrets(context.WithValue(t.Context(), locationKey{}, location{cacheDir: t.TempDir(), workspace: root}))
	envelope := func(tool string, input map[string]any) string {
		raw, err := json.Marshal(map[string]any{
			"session_id": "s1", "hook_event_name": "PreToolUse", "tool_name": tool, "cwd": root, "tool_input": input,
		})
		require.NoError(t, err)
		return string(raw)
	}

	grep := Judge(ctx, deps, Request{Input: envelope("Grep", map[string]any{"pattern": "HandleRequest", "path": "internal", "output_mode": "content"})})
	grepShape := verdictWithRule("deny", string(denyRuleSymbolSearch))
	grepShape.NextSteps = grep.NextSteps // the served remedy is the search rule's own, tested there
	assert.Equal(t, grepShape, unworded(grep))
	assert.Contains(t, grep.Reason, "refs HandleRequest --occurrences")

	body := Judge(ctx, deps, Request{Input: envelope("Grep", map[string]any{
		"pattern": "func HandleRequest", "path": "internal/api/handler.go",
		"output_mode": "content", "-A": 20,
	})})
	assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleGrepReader)}, judgedAs(body), body.Reason)
	assert.Contains(t, body.Reason, "refs HandleRequest --source")

	glob := Judge(ctx, deps, Request{Input: envelope("Glob", map[string]any{"pattern": "**/handler.go", "path": "internal/api"})})
	globShape := verdictWithRule("deny", string(denyRuleSearchTranslation))
	globShape.NextSteps = glob.NextSteps
	assert.Equal(t, globShape, unworded(glob))
	assert.Contains(t, glob.Reason, "answers this search exactly")
	assert.Contains(t, storedVerdict(t, ctx.Value(locationKey{}).(location).cacheDir, glob.Reason), "file:internal/api/gen/handler.go",
		"the answer itself is in the stored verdict")

	// Codex displays Search and sends its shell command to PreToolUse.
	for _, command := range []string{
		"rg --files -g '**/handler.go' internal/api",
		"rg --files -g'handler.go' internal/api",
	} {
		search := Judge(ctx, deps, Request{Input: envelope("exec_command", map[string]any{"cmd": command, "workdir": root})})
		assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleSearchTranslation)}, judgedAs(search), command)
		details := storedVerdict(t, ctx.Value(locationKey{}).(location).cacheDir, search.Reason)
		assert.Contains(t, details, "query kind=file", command)
		assert.Contains(t, details, "file:internal/api/handler.go", command)
		assert.Contains(t, details, "file:internal/api/gen/handler.go", command)
	}

	text := Judge(ctx, deps, Request{Input: envelope("Grep", map[string]any{"pattern": "serves one request", "path": "internal"})})
	assert.NotEqual(t, verdict.Deny, text.Decision, text.Reason)

	textContext := Judge(ctx, deps, Request{Input: envelope("Grep", map[string]any{
		"pattern": "serves one request", "path": "internal/api/handler.go",
		"output_mode": "content", "-C": 3,
	})})
	assert.NotEqual(t, verdict.Deny, textContext.Decision, textContext.Reason)
}

// TestJudgeRefusesAReadOfAJobRecord pins that the host's own read tool reaches the
// job-record rule, in a tree with no job store.
func TestJudgeRefusesAReadOfAJobRecord(t *testing.T) {
	testkit.Isolate(t)
	root := writeTree(t, map[string]string{
		"rec.json":   `{"api_version": "safetyscissors.job/v1alpha1", "id": "a/b"}`,
		"plain.json": `{"id": "a/b"}`,
	})
	deps := strict(testDependencies())
	ctx := withSecrets(context.WithValue(t.Context(), locationKey{}, location{cacheDir: t.TempDir(), workspace: root}))
	tools := testTools(t)
	read := func(file string) verdict.Judgment {
		raw, err := json.Marshal(map[string]any{
			"session_id": "s1", "hook_event_name": "PreToolUse", "tool_name": "Read", "cwd": root,
			"tool_input": map[string]any{"file_path": filepath.Join(root, file)},
		})
		require.NoError(t, err)
		return Judge(ctx, deps, Request{Tools: tools, Input: string(raw)})
	}

	rec := read("rec.json")
	assert.Equal(t, verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleJobRecordRead)}, judgedAs(rec), rec.Reason)
	assert.Contains(t, rec.Reason, "describe job --stdin < "+filepath.Join(root, "rec.json"))
	plain := read("plain.json")
	assert.NotEqual(t, verdict.Deny, plain.Decision, plain.Reason)
}
