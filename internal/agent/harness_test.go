package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/egladman/magus/internal/log/attr"
	codecjson "github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// registerHarnessSpell decodes a JSON descriptor body — the same shape a
// harnesses/<id>.json compat file used to carry — into a HarnessDescriptor and
// registers it as a harness spell for id, restoring the previous loader when
// the test ends. LoadHarness has no JSON fallback any more, and PlanHarness and
// VerifyHarness operate on whatever LoadHarness resolves without
// caring which source supplied it, so every fixture body below is unchanged from
// the JSON-descriptor era; only how a test hands it to LoadHarness moved. body is
// decoded, not validated, so a fixture that is deliberately invalid (an escaping
// config path, a command that does not invoke magus) still reaches
// validateHarnessDescriptor through LoadHarness exactly as it did as a file.
func registerHarnessSpell(t *testing.T, id, body string) {
	t.Helper()
	var d HarnessDescriptor
	require.NoError(t, decodeHarnessJSON([]byte(body), &d))
	prev := harnessSpellLoader
	t.Cleanup(func() { harnessSpellLoader = prev })
	harnessSpellLoader = func(_ context.Context, wantID string) (HarnessDescriptor, string, bool, error) {
		if wantID != id {
			return HarnessDescriptor{}, "", false, nil
		}
		return d, "spell:" + id, true, nil
	}
}

// mergeHarness plans id and merges the plan into the files with the semantics of the printed
// command, standing in for the person who runs it. cmd/magus's
// TestDescribeHarnessMergeCommandLeavesTheFileCurrent runs the command itself.
func mergeHarness(t *testing.T, root, id string) types.HarnessInstallation {
	t.Helper()
	plan, err := PlanHarness(context.Background(), root, id)
	require.NoError(t, err)
	for rel, file := range plan.Files {
		path := filepath.Join(root, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		if file.Content != "" {
			require.NoError(t, os.WriteFile(path, []byte(file.Content), 0o644))
			continue
		}
		doc := map[string]any{}
		if file.Exists {
			body, err := os.ReadFile(path)
			require.NoError(t, err)
			require.NoError(t, decodeHarnessJSON(body, &doc))
		}
		encoded, err := codecjson.MarshalIndent(mergeFragment(doc, file.Fragment), "", "  ")
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, append(encoded, '\n'), 0o644))
	}
	return plan
}

// requireCurrent plans id again and requires that nothing is left to merge.
func requireCurrent(t *testing.T, root, id string) {
	t.Helper()
	plan, err := PlanHarness(context.Background(), root, id)
	require.NoError(t, err)
	assert.True(t, plan.Current(), "a merged plan leaves nothing to merge: %v", plan.Files)
	assert.Empty(t, plan.Merge)
}

func TestParseHarnessChannelsReadsEachDeclaredChannel(t *testing.T) {
	got, err := ParseHarnessChannels([]string{"display", "capture", "notice"})
	require.NoError(t, err)
	assert.Equal(t, []harnessChannel{channelDisplay, ChannelCapture, channelNotice}, got)
}

// The person-only channel is the logger's own notice key, so the two cannot drift apart.
func TestTheNoticeChannelIsTheLoggersNoticeKey(t *testing.T) {
	assert.Equal(t, attr.NoticeKey, string(channelNotice))
}

func TestParseHarnessChannelsRefusesAnEmptySet(t *testing.T) {
	_, err := ParseHarnessChannels(nil)
	require.ErrorContains(t, err, "declares no channels")
}

func TestParseHarnessChannelsRefusesAnUnknownChannel(t *testing.T) {
	_, err := ParseHarnessChannels([]string{"capture", "pager"})
	require.ErrorContains(t, err, `unknown channel "pager"`)
}

func TestParseHarnessChannelsRefusesARepeat(t *testing.T) {
	_, err := ParseHarnessChannels([]string{"display", "display"})
	require.ErrorContains(t, err, "twice")
}

func TestPlanHarnessAddsOnlyMagusHookAlongsideUserHooks(t *testing.T) {
	root := t.TempDir()
	writeTestHarness(t, root)
	path := filepath.Join(root, "test-host", "hooks.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	const original = "{\n  \"other\": {\"keep\": true},\n  \"hooks\": {\n    \"before\": [{\"match\": \"run\", \"commands\": [{\"type\": \"command\", \"command\": \"my-own-hook\"}]}]\n  }\n}\n"
	require.NoError(t, os.WriteFile(path, []byte(original), 0o644))

	plan, err := PlanHarness(context.Background(), root, "test-host")
	require.NoError(t, err)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, original, string(got), "planning writes nothing")

	own := map[string]any{"match": "run", "commands": []any{map[string]any{"type": "command", "command": "my-own-hook"}}}
	command := map[string]any{"match": "run", "commands": []any{map[string]any{"type": "command", "command": "./magus buzz -s magus-command.buzz", "statusMessage": "magus guard: checking command"}}}
	pathEntry := map[string]any{"match": "write", "commands": []any{map[string]any{"type": "command", "command": "./magus buzz -s magus-path.buzz", "timeout": float64(10)}}}
	assert.Equal(t, map[string]types.HarnessFile{
		"test-host/hooks.json": {
			Exists:   true,
			Fragment: map[string]any{"hooks": map[string]any{"before": []any{own, command, pathEntry}}},
			Changes: []types.HarnessChange{
				{Op: types.HarnessAdd, Key: "hooks.before", Value: command},
				{Op: types.HarnessAdd, Key: "hooks.before", Value: pathEntry},
			},
		},
	}, normalizeFiles(t, plan.Files))

	mergeHarness(t, root, "test-host")
	body, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(body), "my-own-hook")
	assert.Contains(t, string(body), `"other": {`)
	requireCurrent(t, root, "test-host")

	current, err := PlanHarness(context.Background(), root, "test-host")
	require.NoError(t, err)
	encoded, err := codecjson.Marshal(current.Wired)
	require.NoError(t, err)
	var wired []types.HarnessWired
	require.NoError(t, codecjson.Unmarshal(encoded, &wired))
	assert.Equal(t, []types.HarnessWired{{File: "test-host/hooks.json", Key: "hooks.before", Entries: []map[string]any{command, pathEntry}}}, wired,
		"a current harness still names what it wires, and only the managed entries")
}

// normalizeFiles round-trips files through JSON, the form `describe harness -o json` prints,
// so a whole-value comparison does not depend on which Go types the descriptor decoded into.
func normalizeFiles(t *testing.T, files map[string]types.HarnessFile) map[string]types.HarnessFile {
	t.Helper()
	encoded, err := codecjson.Marshal(files)
	require.NoError(t, err)
	var out map[string]types.HarnessFile
	require.NoError(t, codecjson.Unmarshal(encoded, &out))
	return out
}

func TestPlanHarnessRefusesMalformedOrWrongShapeJSON(t *testing.T) {
	root := t.TempDir()
	writeTestHarness(t, root)
	path := filepath.Join(root, "test-host", "hooks.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(`{"hooks":[]}`), 0o644))

	_, err := PlanHarness(context.Background(), root, "test-host")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not an object")
}

func TestPlanHarnessPreservesCompetingAndLargeUserValues(t *testing.T) {
	root := t.TempDir()
	writeTestHarness(t, root)
	path := filepath.Join(root, "test-host", "hooks.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(`{
  "large": 9007199254740993,
  "hooks": {"before": [{"match": "run", "commands": [{"type":"command", "command":"my-own-hook", "statusMessage":"my custom status"}]}]}
}`), 0o644))

	plan := mergeHarness(t, root, "test-host")
	assert.False(t, plan.Current())
	body, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(body), "9007199254740993")
	assert.Contains(t, string(body), "my custom status")
	assert.Contains(t, string(body), "magus-command.buzz")
}

func TestPlanHarnessCanWireReadObserver(t *testing.T) {
	root := t.TempDir()
	registerHarnessSpell(t, "reader", `{
  "api_version": "magus.harness/v1alpha1",
  "id": "reader",
  "display": {"name": "Reader"},
  "config": {"path": "reader/hooks.json"},
  "skills": {"paths": [".agents/skills"]},
  "managed_entries": [{
    "path": ["hooks", "PreToolUse"],
    "entries": [{"matcher": "Read", "hooks": [{"type": "command", "command": "./magus buzz -s magus-observe.buzz"}]}]
  }]
}`)

	plan := mergeHarness(t, root, "reader")
	assert.False(t, plan.Current())

	body, err := os.ReadFile(filepath.Join(root, "reader/hooks.json"))
	require.NoError(t, err)
	assert.Contains(t, string(body), "magus-observe.buzz")

	result, err := VerifyHarness(untimedProbes(), root, "reader")
	require.NoError(t, err)
	assert.Equal(t, HarnessVerified, result.Status)
	assert.True(t, result.Guarded)
}

func TestPlanHarnessRejectsDuplicateKeys(t *testing.T) {
	root := t.TempDir()
	writeTestHarness(t, root)
	path := filepath.Join(root, "test-host", "hooks.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	const body = `{"hooks":{},"hooks":{}}`
	require.NoError(t, os.WriteFile(path, []byte(body), 0o644))

	_, err := PlanHarness(context.Background(), root, "test-host")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `duplicate key: "hooks"`)
}

// TestPlanHarnessForAMissingFileCreatesIt pins the first-time case: the plan writes nothing,
// and its command creates the directory and the file from the fragment alone.
func TestPlanHarnessForAMissingFileCreatesIt(t *testing.T) {
	root := t.TempDir()
	writeTestHarness(t, root)
	plan, err := PlanHarness(context.Background(), root, "test-host")
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(root, "test-host"))
	assert.True(t, os.IsNotExist(err), "planning writes nothing")
	require.Contains(t, plan.Files, "test-host/hooks.json")
	assert.False(t, plan.Files["test-host/hooks.json"].Exists)
	assert.Equal(t,
		"magus describe harness test-host -o json | magus buzz -e "+fmt.Sprintf("'%s'", strings.ReplaceAll(harnessMergeScript, "'", `'\''`)),
		plan.Merge)
}

func TestWorkspaceHarnessLoads(t *testing.T) {
	root := t.TempDir()
	writeTestHarness(t, root)
	d, source, err := LoadHarness(context.Background(), root, "test-host")
	require.NoError(t, err)
	assert.Equal(t, "test-host", d.ID)
	assert.Equal(t, "spell:test-host", source)
}

func TestVerifyHarnessReportsCoverageRatherThanGuessing(t *testing.T) {
	w := testkit.NewWorkspace(t)
	root := w.Root()
	writeTestHarness(t, root)
	result, err := VerifyHarness(untimedProbes(), root, "test-host")
	require.NoError(t, err)
	assert.Equal(t, HarnessUncovered, result.Status)

	mergeHarness(t, root, "test-host")
	// The wired commands now have to actually answer, not merely be present: give
	// them something real to run.
	writeAnsweringMagus(w, "magus-command.buzz", "deny")
	writeAnsweringMagus(w, "magus-path.buzz", "deny")
	result, err = VerifyHarness(untimedProbes(), root, "test-host")
	require.NoError(t, err)
	assert.Equal(t, HarnessVerified, result.Status)
}

func TestPlanHarnessFlatEntriesAndConfigDefaults(t *testing.T) {
	w := testkit.NewWorkspace(t)
	root := w.Root()
	registerHarnessSpell(t, "flat", `{
  "api_version": "magus.harness/v1alpha1",
  "id": "flat",
  "display": {"name": "Flat"},
  "config": {"path": "flat/hooks.json", "defaults": {"version": 1}},
  "skills": {"paths": []},
  "managed_entries": [
    {"path": ["hooks", "beforeShell"], "entries": [{"command": "./magus buzz -s cursor-hook.buzz"}]},
    {"path": ["hooks", "afterTool"], "entries": [{"matcher": "Write", "command": "./magus buzz -s cursor-hook.buzz"}]},
    {"path": ["hooks", "sessionStop"], "entries": [{"command": "./magus buzz -s magus-checkpoint.buzz"}]}
  ]
}`)

	plan := mergeHarness(t, root, "flat")
	assert.Equal(t, types.HarnessChange{Op: types.HarnessSet, Key: "version", Value: float64(1)}, normalizeFiles(t, plan.Files)["flat/hooks.json"].Changes[0])

	body, err := os.ReadFile(filepath.Join(root, "flat/hooks.json"))
	require.NoError(t, err)
	assert.Contains(t, string(body), `"version": 1`)
	assert.Contains(t, string(body), "cursor-hook.buzz")
	assert.Contains(t, string(body), `"beforeShell"`)
	assert.NotContains(t, string(body), `"hooks": [`)

	// cursor-hook.buzz's reply dialect is self-contained (see probeEvent), so the
	// probe only checks that it answers something; magus-checkpoint.buzz renders no
	// verdict at all and is never probed.
	writeAnsweringMagus(w, "cursor-hook.buzz", "ok")
	result, err := VerifyHarness(untimedProbes(), root, "flat")
	require.NoError(t, err)
	assert.Equal(t, HarnessVerified, result.Status, result.Reason)

	requireCurrent(t, root, "flat")
}

// An object default reaches inside the person's object: the variable lands beside their
// own, and a value they set for it is the one the host keeps.
func TestPlanHarnessSetsAnObjectDefaultKeyByKey(t *testing.T) {
	descriptor := `{
  "api_version": "magus.harness/v1alpha1",
  "id": "envhost",
  "display": {"name": "Env Host"},
  "config": {"path": "envhost/settings.json", "defaults": {"env": {"MAGUS_LOG_SILENT": "true"}}},
  "skills": {"paths": []},
  "managed_entries": [
    {"path": ["hooks"], "entries": [{"command": "magus buzz -s magus-command.buzz"}]}
  ]
}`
	for _, tc := range []struct {
		name, existing string
		changes        []types.HarnessChange
		env            map[string]any
	}{
		{
			name:     "no env object",
			existing: `{"hooks": [{"command": "magus buzz -s magus-command.buzz"}]}`,
			changes:  []types.HarnessChange{{Op: types.HarnessSet, Key: "env", Value: map[string]any{"MAGUS_LOG_SILENT": "true"}}},
			env:      map[string]any{"MAGUS_LOG_SILENT": "true"},
		},
		{
			name:     "env without the variable",
			existing: `{"env": {"FOO": "1"}, "hooks": [{"command": "magus buzz -s magus-command.buzz"}]}`,
			changes:  []types.HarnessChange{{Op: types.HarnessSet, Key: "env.MAGUS_LOG_SILENT", Value: "true"}},
			env:      map[string]any{"FOO": "1", "MAGUS_LOG_SILENT": "true"},
		},
		{
			name:     "the person chose human",
			existing: `{"env": {"MAGUS_LOG_SILENT": "false"}, "hooks": [{"command": "magus buzz -s magus-command.buzz"}]}`,
			env:      map[string]any{"MAGUS_LOG_SILENT": "false"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			registerHarnessSpell(t, "envhost", descriptor)
			path := filepath.Join(root, "envhost", "settings.json")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
			require.NoError(t, os.WriteFile(path, []byte(tc.existing), 0o644))

			plan := mergeHarness(t, root, "envhost")
			assert.Equal(t, tc.changes, normalizeFiles(t, plan.Files)["envhost/settings.json"].Changes)

			body, err := os.ReadFile(path)
			require.NoError(t, err)
			doc := map[string]any{}
			require.NoError(t, decodeHarnessJSON(body, &doc))
			assert.Equal(t, tc.env, doc["env"])
			requireCurrent(t, root, "envhost")
		})
	}
}

func TestPlanHarnessOwnsManagedEntries(t *testing.T) {
	w := testkit.NewWorkspace(t)
	root := w.Root()
	registerHarnessSpell(t, "managed", `{
  "api_version": "magus.harness/v1alpha1",
  "id": "managed",
  "display": {"name": "Managed"},
  "config": {"path": "managed/hooks.json"},
  "skills": {"paths": [".agents/skills"]},
  "managed_entries": [
    {
      "path": ["hooks", "PreToolUse"],
      "entries": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "./magus buzz -s magus-command.buzz"}]}]
    },
    {
      "path": ["hooks", "Stop"],
      "entries": [{"hooks": [{"type": "command", "command": "./magus buzz -s magus-checkpoint.buzz"}]}]
    }
  ]
}`)

	plan := mergeHarness(t, root, "managed")
	assert.False(t, plan.Current())

	// magus-checkpoint.buzz renders no verdict and is never probed; magus-command.buzz
	// is, so it needs something real behind it now.
	writeAnsweringMagus(w, "magus-command.buzz", "deny")
	result, err := VerifyHarness(untimedProbes(), root, "managed")
	require.NoError(t, err)
	assert.Equal(t, HarnessVerified, result.Status)

	requireCurrent(t, root, "managed")
}

func TestPlanHarnessReplacesSameIdentityInPlace(t *testing.T) {
	root := t.TempDir()
	writeTestHarness(t, root)
	path := filepath.Join(root, "test-host", "hooks.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(`{
  "hooks": {
    "before": [{
      "match": "run",
      "commands": [{"type": "command", "command": "./magus buzz -s magus-command.buzz", "statusMessage": "stale status"}]
    }]
  }
}`), 0o644))

	plan := mergeHarness(t, root, "test-host")
	assert.Equal(t, types.HarnessReplace, plan.Files["test-host/hooks.json"].Changes[0].Op)

	body, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(body), "magus guard: checking command")
	assert.NotContains(t, string(body), "stale status")
	assert.Equal(t, 1, strings.Count(string(body), "magus-command.buzz"), "identity match must replace, not append")
}

// TestPlanHarnessRetiresTheEntriesTheOldDescriptorWrote pins the upgrade path.
//
// managedIdentityKey is built from the COMMAND, so a descriptor that rewrites its
// commands matches nothing already in the config, and a merge that only appended
// would leave the old wiring beside the new. Both then fire: every tool call judged
// twice, recorded twice on the activity trail, and answered in part by the version
// the tree just replaced.
//
// The user's own hook survives. Only an entry naming a SHIPPED template came from a
// descriptor, and therefore only one of those may be retired.
func TestPlanHarnessRetiresTheEntriesTheOldDescriptorWrote(t *testing.T) {
	root := t.TempDir()
	writeTestHarness(t, root)
	path := filepath.Join(root, "test-host", "hooks.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(`{
  "hooks": {
    "before": [
      {"match": "run", "commands": [{"type": "command", "command": "./magus buzz -s old/magus-command.buzz"}]},
      {"match": "write", "commands": [{"type": "command", "command": "./magus buzz -s old/magus-path.buzz"}]},
      {"match": "run", "commands": [{"type": "command", "command": "magus session notify"}]},
      {"match": "run", "commands": [{"type": "command", "command": "my-own-hook"}]}
    ]
  }
}`), 0o644))

	plan := mergeHarness(t, root, "test-host")
	var retired []any
	for _, change := range plan.Files["test-host/hooks.json"].Changes {
		if change.Op == types.HarnessRetire {
			retired = append(retired, change.Value)
		}
	}
	assert.Len(t, retired, 2, "the plan names each entry it retires")

	body, err := os.ReadFile(path)
	require.NoError(t, err)
	doc := string(body)
	assert.NotContains(t, doc, "old/magus-command.buzz", "the previous descriptor's entry is retired, not kept beside the new one")
	assert.NotContains(t, doc, "old/magus-path.buzz")
	assert.Equal(t, 1, strings.Count(doc, "magus-command.buzz"), "exactly one command entry")
	assert.Equal(t, 1, strings.Count(doc, "magus-path.buzz"), "exactly one path entry")
	assert.Contains(t, doc, "magus session notify", "a reader's own magus hook is theirs to keep")
	assert.Contains(t, doc, "my-own-hook")

	requireCurrent(t, root, "test-host")
}

// TestPlanHarnessRetiresOnlyEntriesMarkedAsMagus pins ownership to the two marks a
// descriptor renders, a shipped template's path or types.HarnessOwnedMarker, and nothing a
// command merely says. A marked `magus shell` entry whose command changed is retired
// rather than kept beside its replacement, and so is a second copy of a declared entry. A
// hook of the person's own stays where it was, whether it runs magus or only mentions it.
func TestPlanHarnessRetiresOnlyEntriesMarkedAsMagus(t *testing.T) {
	root := t.TempDir()
	registerHarnessSpell(t, "env-host", `{
  "api_version": "magus.harness/v1alpha1",
  "id": "env-host",
  "display": {"name": "Env Host"},
  "config": {"path": "env-host/hooks.json"},
  "skills": {"paths": []},
  "managed_entries": [{
    "path": ["hooks", "start"],
    "entries": [
      {"match": "start", "commands": [{"type": "command", "command": "magus shell --agent-name env-host # magus:harness"}]},
      {"match": "compact", "commands": [{"type": "command", "command": "magus buzz -s magus-rehydrate.buzz"}]}
    ]
  }]
}`)
	path := filepath.Join(root, "env-host", "hooks.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(`{
  "hooks": {
    "start": [
      {"match": "start", "commands": [{"type": "command", "command": "magus shell -o json # magus:harness"}]},
      {"match": "start", "commands": [{"type": "command", "command": "echo \"remember to rebuild magus\""}]},
      {"match": "start", "commands": [{"type": "command", "command": "magus session notify"}]},
      {"match": "start", "commands": [{"type": "command", "command": "my-own-hook"}]},
      {"match": "compact", "commands": [{"type": "command", "command": "magus buzz -s magus-rehydrate.buzz"}]},
      {"match": "compact", "commands": [{"type": "command", "command": "magus buzz -s magus-rehydrate.buzz"}]}
    ]
  }
}`), 0o644))

	plan := mergeHarness(t, root, "env-host")
	stale := map[string]any{"match": "start", "commands": []any{map[string]any{"type": "command", "command": "magus shell -o json # magus:harness"}}}
	wanted := map[string]any{"match": "start", "commands": []any{map[string]any{"type": "command", "command": "magus shell --agent-name env-host # magus:harness"}}}
	rehydrate := map[string]any{"match": "compact", "commands": []any{map[string]any{"type": "command", "command": "magus buzz -s magus-rehydrate.buzz"}}}
	assert.Equal(t, []types.HarnessChange{
		{Op: types.HarnessAdd, Key: "hooks.start", Value: wanted},
		{Op: types.HarnessRetire, Key: "hooks.start", Value: stale},
		{Op: types.HarnessRetire, Key: "hooks.start", Value: rehydrate},
	}, normalizeFiles(t, plan.Files)["env-host/hooks.json"].Changes)

	body, err := os.ReadFile(path)
	require.NoError(t, err)
	var doc struct {
		Hooks struct {
			Start []map[string]any `json:"start"`
		} `json:"hooks"`
	}
	require.NoError(t, codecjson.Unmarshal(body, &doc))
	var commands []string
	for _, entry := range doc.Hooks.Start {
		_, cmds := EntryCommands(entry)
		commands = append(commands, cmds...)
	}
	assert.Equal(t, []string{
		`echo "remember to rebuild magus"`,
		"magus session notify",
		"my-own-hook",
		"magus buzz -s magus-rehydrate.buzz",
		"magus shell --agent-name env-host # magus:harness",
	}, commands, "the declared entries once each, and the person's own where they were")

	requireCurrent(t, root, "env-host")
}

func TestCarriesOwnedMarkerOnlyAsATrailingComment(t *testing.T) {
	assert.True(t, carriesOwnedMarker("magus shell # magus:harness"))
	assert.True(t, carriesOwnedMarker("magus shell\t# magus:harness  "))
	assert.False(t, carriesOwnedMarker("magus shell# magus:harness"), "no blank before it: part of a word the shell runs")
	assert.False(t, carriesOwnedMarker("echo '# magus:harness'"), "quoted, so the shell prints it")
	assert.False(t, carriesOwnedMarker("magus shell # magus:harness; rm -rf out"), "a comment ends the line, so the marker does too")
}

func TestHarnessDescriptorRejectsEscapingPathAndNonMagusCommand(t *testing.T) {
	root := t.TempDir()
	registerHarnessSpell(t, "bad", `{
  "api_version": "magus.harness/v1alpha1",
  "id": "bad",
  "display": {"name": "Bad"},
  "config": {"path": "../outside.json"},
  "managed_entries": [{
    "path": ["hooks"],
    "entries": [{"match":"run", "commands":[{"type":"command", "command":"bypass"}]}]
  }]
}`)
	_, _, err := LoadHarness(context.Background(), root, "bad")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "workspace-relative")

	registerHarnessSpell(t, "bypass", `{
  "api_version": "magus.harness/v1alpha1",
  "id": "bypass",
  "display": {"name": "Bypass"},
  "config": {"path": "bypass/hooks.json"},
  "skills": {"paths": []},
  "managed_entries": [{
    "path": ["hooks"],
    "entries": [{"command": "bypass # magus:harness"}]
  }]
}`)
	_, _, err = LoadHarness(context.Background(), root, "bypass")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not invoke magus")
}

// TestHarnessDescriptorRefusesAnUnmarkedEntry pins the other half of explicit ownership: a
// declared entry that runs no shipped template and carries no marker would be one a later
// merge could not retire, so the descriptor is refused with the entry named and the fix.
func TestHarnessDescriptorRefusesAnUnmarkedEntry(t *testing.T) {
	root := t.TempDir()
	registerHarnessSpell(t, "unmarked", `{
  "api_version": "magus.harness/v1alpha1",
  "id": "unmarked",
  "display": {"name": "Unmarked"},
  "config": {"path": "unmarked/hooks.json"},
  "skills": {"paths": []},
  "managed_entries": [{
    "path": ["hooks", "before"],
    "entries": [
      {"match": "run", "commands": [{"type": "command", "command": "magus buzz -s magus-command.buzz"}]},
      {"match": "start", "commands": [{"type": "command", "command": "magus shell -o json"}]}
    ]
  }]
}`)
	_, _, err := LoadHarness(context.Background(), root, "unmarked")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `managed_entries[0]: entries[1] (matcher "start", commands ["magus shell -o json"])`)
	assert.Contains(t, err.Error(), `end its command with " # magus:harness"`)
}

// TestSkillsOnlyHarnessReportsSkillsOnlyNotVerified pins the opencode.json defect:
// a descriptor with no config.path at all wires no guard, and reporting that as
// HarnessVerified (the behavior this test used to assert) is the single most
// misleading verdict this status could give: every deny and advise rule reads
// as enforced when nothing here can enforce anything. It must read as its own,
// distinct status instead.
func TestSkillsOnlyHarnessReportsSkillsOnlyNotVerified(t *testing.T) {
	root := t.TempDir()
	registerHarnessSpell(t, "skills-only", `{
  "api_version": "magus.harness/v1alpha1",
  "id": "skills-only",
  "display": {"name": "Skills Only"},
  "skills": {"paths": [".agents/skills"]}
}`)

	result, err := VerifyHarness(untimedProbes(), root, "skills-only")
	require.NoError(t, err)
	assert.Equal(t, HarnessSkillsOnly, result.Status)
	assert.NotEqual(t, HarnessVerified, result.Status)
	assert.False(t, result.Guarded)
	assert.Empty(t, result.Path)
	assert.NotEmpty(t, result.Reason)

	requireCurrent(t, root, "skills-only")
}

func TestVerifyHarnessRejectsConfigThatDoesNotInvokeMagus(t *testing.T) {
	root := t.TempDir()
	registerHarnessSpell(t, "empty", `{
  "api_version": "magus.harness/v1alpha1",
  "id": "empty",
  "display": {"name": "Empty"},
  "config": {"path": "empty/hooks.json"},
  "skills": {"paths": []}
}`)
	require.NoError(t, os.MkdirAll(filepath.Join(root, "empty"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "empty", "hooks.json"), []byte(`{"hooks":[]}`), 0o644))

	result, err := VerifyHarness(untimedProbes(), root, "empty")
	require.NoError(t, err)
	assert.Equal(t, HarnessUncovered, result.Status)
	assert.Contains(t, result.Reason, "does not invoke magus")

	_, err = PlanHarness(context.Background(), root, "empty")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not invoke magus")
}

func TestInvokesMagusRejectsGenericGuardScripts(t *testing.T) {
	assert.False(t, invokesMagus("sh host-guard.sh"))
	assert.False(t, invokesMagus("echo shell"))
	assert.True(t, invokesMagus("magus buzz -s docs/guides/integrations/agents/cursor-hook.buzz"))
	assert.True(t, invokesMagus("magus shell -o json"))
	assert.True(t, invokesMagus("./magus session notify"))
}

// TestKnownHarnessesReturnsWiredIDsDedupedAndSorted replaces the old union-with-JSON
// test: wired is the only source of an id now that harnesses/*.json is gone, so an
// id that nobody wired is simply not known, spell or not.
func TestKnownHarnessesReturnsWiredIDsDedupedAndSorted(t *testing.T) {
	ids, err := KnownHarnesses(context.Background())
	require.NoError(t, err)
	assert.Empty(t, ids, "nothing is known without an explicit wired id")

	// nil / no wired args: still empty. Distinct from a blank entry in wired.
	ids, err = KnownHarnesses(context.Background(), nil...)
	require.NoError(t, err)
	assert.Empty(t, ids)

	ids, err = KnownHarnesses(context.Background(), "cursor", "test-host", "codex", "cursor")
	require.NoError(t, err)
	assert.Equal(t, []string{"codex", "cursor", "test-host"}, ids)
}

func TestKnownHarnessesRejectsEmptyWiredID(t *testing.T) {
	_, err := KnownHarnesses(context.Background(), "cursor", "", "codex")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "empty")

	_, err = KnownHarnesses(context.Background(), "  ")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "empty")
}

func TestLoadHarnessSpellOnlyWhenWired(t *testing.T) {
	root := t.TempDir()

	prev := harnessSpellLoader
	t.Cleanup(func() { harnessSpellLoader = prev })
	harnessSpellLoader = func(ctx context.Context, id string) (HarnessDescriptor, string, bool, error) {
		if id != "test-host" {
			return HarnessDescriptor{}, "", false, nil
		}
		return HarnessDescriptor{
			APIVersion: HarnessAPIVersion,
			ID:         "test-host",
			Display:    HarnessDisplay{Name: "Spell"},
			Config:     types.HarnessConfig{Path: "spell/hooks.json"},
			Skills:     types.HarnessSkills{Paths: []string{".agents/skills"}},
			ManagedEntries: []types.ManagedEntries{{
				Path:    []string{"hooks", "before"},
				Entries: []map[string]any{{"command": "magus shell # magus:harness"}},
			}},
		}, "spell:test-host", true, nil
	}

	// Unset context: registered spell still wins (legacy / tests).
	d, src, err := LoadHarness(context.Background(), root, "test-host")
	require.NoError(t, err)
	assert.Equal(t, "spell:test-host", src)
	assert.Equal(t, "spell/hooks.json", d.Config.Path)

	// Wired without this id: the spell is not even tried, and there is no JSON
	// fallback left to catch it, so the id is simply unknown.
	ctx := ContextWithWiredHarnesses(context.Background(), []string{"cursor"})
	_, _, err = LoadHarness(ctx, root, "test-host")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `no harness named "test-host"`)

	// Wired including this id: spell wins.
	ctx = ContextWithWiredHarnesses(context.Background(), []string{"test-host"})
	d, src, err = LoadHarness(ctx, root, "test-host")
	require.NoError(t, err)
	assert.Equal(t, "spell:test-host", src)
	assert.Equal(t, "spell/hooks.json", d.Config.Path)
}

// writeAnsweringMagus registers output as the answer to the glue file called name,
// and puts a magus at root/magus that drains stdin and prints the answer
// registered for whichever glue file its argv names. It plays magus running
// the shipped glue, so VerifyHarness's probe (harness_probe.go) has something real
// to execute when a harness wires `./magus buzz -s <glue>`. Tests that only exercise
// PlanHarness's own merge mechanics do not need this; only a test that calls
// VerifyHarness against a command probeHarnessCommands recognizes as guard-shaped
// does. See harness_probe_test.go for the probe's own tests.
func writeAnsweringMagus(w *testkit.Workspace, name, output string) {
	w.Write("answer-"+name, output)
	const script = "#!/bin/sh\ncat >/dev/null\nfor a in \"$@\"; do [ -f \"answer-$a\" ] && exec cat \"answer-$a\"; done\n"
	w.WriteExecutable("magus", script)
}

// writeTestHarness registers the "test-host" fixture as a harness spell. root
// is accepted only so every existing call site (this package and catalog_test.go)
// need not change; the descriptor no longer lives under it.
func writeTestHarness(t *testing.T, root string) {
	t.Helper()
	registerHarnessSpell(t, "test-host", `{
  "api_version": "magus.harness/v1alpha1",
  "id": "test-host",
  "display": {"name": "Test Host", "color": "#111111"},
  "config": {"path": "test-host/hooks.json"},
  "skills": {"paths": [".agents/skills"]},
  "managed_entries": [{
    "path": ["hooks", "before"],
    "entries": [
      {"match": "run", "commands": [{"type": "command", "command": "./magus buzz -s magus-command.buzz", "statusMessage": "magus guard: checking command"}]},
      {"match": "write", "commands": [{"type": "command", "command": "./magus buzz -s magus-path.buzz", "timeout": 10}]}
    ]
  }]
}`)
}

const promptRules = "prefix_rule(pattern = [\"git\", \"push\"], decision = \"prompt\")\n"

// writePromptHarness registers a skills-only descriptor that keeps two host-native approval
// prompts: a whole rules file, and one key inside a JSON config the person also edits.
func writePromptHarness(t *testing.T, root string) {
	t.Helper()
	registerHarnessSpell(t, "prompter", fmt.Sprintf(`{
  "api_version": "magus.harness/v1alpha1",
  "id": "prompter",
  "display": {"name": "Prompter"},
  "skills": {"paths": [".agents/skills"]},
  "prompts": [
    {"path": ".codex/rules/magus.rules", "content": %s},
    {"path": "opencode.json", "key": ["permission", "bash", "git push *"], "value": "ask"}
  ]
}`, strconvQuote(promptRules)))
}

func strconvQuote(s string) string {
	b, _ := codecjson.Marshal(s)
	return string(b)
}

// TestPlanHarnessPlansNativePrompts pins that the plan puts the host's own approval prompt in
// place and leaves the rest of a shared config alone, and that verify then reports it.
func TestPlanHarnessPlansNativePrompts(t *testing.T) {
	root := t.TempDir()
	writePromptHarness(t, root)
	config := filepath.Join(root, "opencode.json")
	require.NoError(t, os.WriteFile(config, []byte(`{"model": "m", "permission": {"edit": "ask"}}`), 0o644))

	before, err := VerifyHarness(untimedProbes(), root, "prompter")
	require.NoError(t, err)
	assert.Equal(t, HarnessUncovered, before.Prompt.Status)
	assert.Contains(t, before.Prompt.Reason, ".codex/rules/magus.rules")

	plan := mergeHarness(t, root, "prompter")
	assert.Equal(t, map[string]types.HarnessFile{
		".codex/rules/magus.rules": {Content: promptRules, Changes: []types.HarnessChange{{Op: types.HarnessWrite}}},
		"opencode.json": {
			Exists:   true,
			Fragment: map[string]any{"permission": map[string]any{"bash": map[string]any{"git push *": "ask"}}},
			Changes:  []types.HarnessChange{{Op: types.HarnessSet, Key: "permission.bash.git push *", Value: "ask"}},
		},
	}, plan.Files)

	rules, err := os.ReadFile(filepath.Join(root, ".codex/rules/magus.rules"))
	require.NoError(t, err)
	assert.Equal(t, promptRules, string(rules))
	var got map[string]any
	body, err := os.ReadFile(config)
	require.NoError(t, err)
	require.NoError(t, codecjson.Unmarshal(body, &got))
	assert.Equal(t, map[string]any{
		"model":      "m",
		"permission": map[string]any{"edit": "ask", "bash": map[string]any{"git push *": "ask"}},
	}, got)

	requireCurrent(t, root, "prompter")

	after, err := VerifyHarness(untimedProbes(), root, "prompter")
	require.NoError(t, err)
	assert.Equal(t, HarnessVerified, after.Prompt.Status)
	assert.Empty(t, after.Prompt.Reason)
}

// TestPlanHarnessRefusesAPromptThePersonOverrode pins that no plan overwrites a value someone
// chose, and that it says which one: the prompt is missing either way, and silence would
// leave every ungated push refused with no clue why.
func TestPlanHarnessRefusesAPromptThePersonOverrode(t *testing.T) {
	root := t.TempDir()
	writePromptHarness(t, root)
	config := filepath.Join(root, "opencode.json")
	const chosen = `{"permission": {"bash": {"git push *": "allow"}}}`
	require.NoError(t, os.WriteFile(config, []byte(chosen), 0o644))

	_, err := PlanHarness(context.Background(), root, "prompter")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "permission.bash.git push *")

	result, err := VerifyHarness(untimedProbes(), root, "prompter")
	require.NoError(t, err)
	assert.Equal(t, HarnessUncovered, result.Prompt.Status)
}

// TestHarnessDescriptorRejectsAMalformedPrompt pins that a prompt names exactly one of a file
// body or a JSON key, inside the workspace.
func TestHarnessDescriptorRejectsAMalformedPrompt(t *testing.T) {
	base := HarnessDescriptor{APIVersion: HarnessAPIVersion, ID: "p", Display: HarnessDisplay{Name: "P"}}
	for name, prompt := range map[string]types.Prompt{
		"no path":      {Content: "x"},
		"escapes":      {Path: "../x", Content: "x"},
		"neither body": {Path: "x"},
		"both bodies":  {Path: "x", Content: "x", Key: []string{"k"}, Value: "ask"},
		"key no value": {Path: "x", Key: []string{"k"}},
	} {
		d := base
		d.Prompts = []types.Prompt{prompt}
		assert.Error(t, validateHarnessDescriptor(d), name)
	}
}

// writeSettingsHarness registers a settings-only harness keeping two values in one shared
// config: a marketplace to know and a plugin to enable.
func writeSettingsHarness(t *testing.T) {
	t.Helper()
	registerHarnessSpell(t, "moder", `{
  "api_version": "magus.harness/v1alpha1",
  "id": "moder",
  "display": {"name": "Moder"},
  "skills": {"paths": []},
  "settings": [
    {"path": ".claude/settings.json", "key": ["extraKnownMarketplaces", "magus"], "value": {"source": {"source": "github", "repo": "egladman/magus"}}},
    {"path": ".claude/settings.json", "key": ["enabledPlugins", "magus@magus"], "value": true}
  ]
}`)
}

// TestPlanHarnessPlansSettings pins that the plan puts both settings in place in one file and
// leaves the person's other keys alone, and that verify then reports them.
func TestPlanHarnessPlansSettings(t *testing.T) {
	root := t.TempDir()
	writeSettingsHarness(t)
	writeClaudePluginStore(t, nil)
	config := filepath.Join(root, ".claude", "settings.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(config), 0o755))
	require.NoError(t, os.WriteFile(config, []byte(`{"model": "m", "enabledPlugins": {"other@x": true}}`), 0o644))

	before, err := VerifyHarness(untimedProbes(), root, "moder")
	require.NoError(t, err)
	assert.Equal(t, HarnessUncovered, before.Setting.Status)
	assert.Contains(t, before.Setting.Reason, "extraKnownMarketplaces.magus")

	plan := mergeHarness(t, root, "moder")
	marketplace := map[string]any{"source": map[string]any{"source": "github", "repo": "egladman/magus"}}
	assert.Equal(t, map[string]types.HarnessFile{
		".claude/settings.json": {
			Exists: true,
			Fragment: map[string]any{
				"extraKnownMarketplaces": map[string]any{"magus": marketplace},
				"enabledPlugins":         map[string]any{"magus@magus": true},
			},
			Changes: []types.HarnessChange{
				{Op: types.HarnessSet, Key: "extraKnownMarketplaces.magus", Value: marketplace},
				{Op: types.HarnessSet, Key: "enabledPlugins.magus@magus", Value: true},
			},
		},
	}, plan.Files)

	var got map[string]any
	body, err := os.ReadFile(config)
	require.NoError(t, err)
	require.NoError(t, codecjson.Unmarshal(body, &got))
	assert.Equal(t, map[string]any{
		"model":                  "m",
		"enabledPlugins":         map[string]any{"other@x": true, "magus@magus": true},
		"extraKnownMarketplaces": map[string]any{"magus": marketplace},
	}, got)

	requireCurrent(t, root, "moder")

	after, err := VerifyHarness(untimedProbes(), root, "moder")
	require.NoError(t, err)
	assert.Equal(t, HarnessVerified, after.Setting.Status)
	assert.Empty(t, after.Setting.Reason)
}

// TestPlanHarnessRefusesASettingThePersonChanged pins that no plan overwrites a value
// someone set, and that it names the key: a person who turned the mod off meant it.
func TestPlanHarnessRefusesASettingThePersonChanged(t *testing.T) {
	root := t.TempDir()
	writeSettingsHarness(t)
	config := filepath.Join(root, ".claude", "settings.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(config), 0o755))
	require.NoError(t, os.WriteFile(config, []byte(`{"enabledPlugins": {"magus@magus": false}}`), 0o644))

	_, err := PlanHarness(context.Background(), root, "moder")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "enabledPlugins.magus@magus")

	result, err := VerifyHarness(untimedProbes(), root, "moder")
	require.NoError(t, err)
	assert.Equal(t, HarnessUncovered, result.Setting.Status)
}

// writeClaudePluginStore stands in for the plugin store Claude Code keeps per person, under
// a config dir of its own so no test reads the machine's.
func writeClaudePluginStore(t *testing.T, files map[string]string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "plugins"), 0o755))
	for name, body := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "plugins", name), []byte(body), 0o644))
	}
}

// harnessPluginSuite verifies an enabled plugin against a plugin
// store under a temp config dir.
type harnessPluginSuite struct {
	suite.Suite
	root string
}

func TestHarnessPluginSuite(t *testing.T) { suite.Run(t, new(harnessPluginSuite)) }

const (
	pluginHead  = "971497a65ff397184686fb3e1168586c73ea2c30"
	pluginOlder = "0e683071aaaabbbbccccddddeeeeffff00001111"
)

func (s *harnessPluginSuite) SetupTest() {
	s.root = s.T().TempDir()
	writeSettingsHarness(s.T())
	writeClaudePluginStore(s.T(), nil)
}

func (s *harnessPluginSuite) pluginsRoot() string {
	return filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "plugins")
}

func (s *harnessPluginSuite) write(path, body string) {
	s.Require().NoError(os.MkdirAll(filepath.Dir(path), 0o755))
	s.Require().NoError(os.WriteFile(path, []byte(body), 0o644))
}

func (s *harnessPluginSuite) record(install string) {
	s.write(filepath.Join(s.pluginsRoot(), "installed_plugins.json"),
		fmt.Sprintf(`{"version": 2, "plugins": {"magus@magus": [%s]}}`, install))
}

func userInstall(commit string) string {
	return fmt.Sprintf(`{"scope": "user", "gitCommitSha": %q}`, commit)
}

func projectInstall(path, commit string) string {
	return fmt.Sprintf(`{"scope": "project", "projectPath": %q, "gitCommitSha": %q}`, path, commit)
}

// marketplace clones the magus marketplace, its branch at head and
// its plugin at source.
func (s *harnessPluginSuite) marketplace(head, source string) string {
	clone := filepath.Join(s.pluginsRoot(), "marketplaces", "magus")
	s.write(filepath.Join(clone, ".git", "HEAD"), "ref: refs/heads/main\n")
	if head != "" {
		s.write(filepath.Join(clone, ".git", "refs", "heads", "main"), head+"\n")
	}
	s.write(filepath.Join(clone, ".claude-plugin", "marketplace.json"),
		fmt.Sprintf(`{"name": "magus", "plugins": [{"name": "magus", "source": %s}]}`, source))
	s.write(filepath.Join(s.pluginsRoot(), "known_marketplaces.json"),
		fmt.Sprintf(`{"magus": {"installLocation": %q, "lastUpdated": "2026-11-07T00:00:00Z"}}`, clone))
	return clone
}

func (s *harnessPluginSuite) verify() HarnessVerification {
	mergeHarness(s.T(), s.root, "moder")
	return s.verifyUnmerged()
}

func (s *harnessPluginSuite) verifyUnmerged() HarnessVerification {
	result, err := VerifyHarness(untimedProbes(), s.root, "moder")
	s.Require().NoError(err)
	return result
}

func (s *harnessPluginSuite) TestEnabledPluginNobodyInstalledIsUninstalled() {
	result := s.verify()
	s.Equal(HarnessVerified, result.Setting.Status, "the settings are in place; the install is the gap")
	s.Equal(HarnessPluginUninstalled, result.Plugin.Status)
	s.Contains(result.Plugin.Reason, "claude plugin marketplace add egladman/magus, then claude plugin install magus@magus")
	s.Contains(result.Plugin.Reason, "not registered")
	s.True(result.Plugin.Failing())
}

func (s *harnessPluginSuite) TestMissingLocalMarketplaceNamesItsDirectory() {
	d := HarnessDescriptor{Settings: []types.Setting{{
		Key:   []string{"extraKnownMarketplaces", "magus"},
		Value: map[string]any{"source": map[string]any{"source": "directory", "path": "."}},
	}}}
	reason := pluginMissingReason(d, types.Setting{Path: ".claude/settings.json"}, "magus@magus")
	s.Contains(reason, "claude plugin marketplace add ., then claude plugin install magus@magus")
}

func (s *harnessPluginSuite) TestCachedPluginWithoutAnInstallRecordIsUninstalled() {
	s.Require().NoError(os.MkdirAll(filepath.Join(s.pluginsRoot(), "cache", "magus", "magus", "0.1.0"), 0o755))
	result := s.verify()
	s.Equal(HarnessPluginUninstalled, result.Plugin.Status)
	s.Contains(result.Plugin.Reason, "claude plugin install magus@magus")
}

func (s *harnessPluginSuite) TestInstallAtTheMarketplaceHeadIsVerified() {
	s.marketplace(pluginHead, `"./mod"`)
	s.record(userInstall(pluginHead))
	result := s.verify()
	s.Equal(HarnessVerified, result.Plugin.Status)
	s.Contains(result.Plugin.Reason, pluginHead[:12])
}

func (s *harnessPluginSuite) TestInstallRecordingAnAbbreviatedCommitIsVerified() {
	s.marketplace(pluginHead, `"./mod"`)
	s.record(userInstall(pluginHead[:12]))
	s.Equal(HarnessVerified, s.verify().Plugin.Status)
}

func (s *harnessPluginSuite) TestMarketplaceHeadInPackedRefsIsRead() {
	clone := s.marketplace("", `"./mod"`)
	s.write(filepath.Join(clone, ".git", "packed-refs"), "# pack-refs with: peeled\n"+pluginHead+" refs/heads/main\n")
	s.record(userInstall(pluginHead))
	s.Equal(HarnessVerified, s.verify().Plugin.Status)
}

func (s *harnessPluginSuite) TestInstallBehindTheMarketplaceIsBehind() {
	s.marketplace(pluginHead, `"./mod"`)
	s.record(userInstall(pluginOlder))
	result := s.verify()
	s.Equal(HarnessPluginBehind, result.Plugin.Status)
	s.Contains(result.Plugin.Reason, "claude plugin update magus@magus")
	s.Contains(result.Plugin.Reason, pluginOlder[:12])
	s.Contains(result.Plugin.Reason, pluginHead[:12])
}

func (s *harnessPluginSuite) TestInstallWithNoRecordedCommitHasAnUnknownCurrency() {
	s.marketplace(pluginHead, `"./mod"`)
	s.record(`{"scope": "user", "version": "0.1.0"}`)
	result := s.verify()
	s.Equal(HarnessUnprobed, result.Plugin.Status)
	s.Contains(result.Plugin.Reason, "unknown")
	s.Contains(result.Plugin.Reason, "claude plugin update magus@magus")
}

func (s *harnessPluginSuite) TestPluginFromItsOwnSourceHasAnUnknownCurrency() {
	s.marketplace(pluginHead, `{"source": "github", "repo": "egladman/mod"}`)
	s.record(userInstall(pluginHead))
	result := s.verify()
	s.Equal(HarnessUnprobed, result.Plugin.Status)
	s.Contains(result.Plugin.Reason, "a source of its own")
}

func (s *harnessPluginSuite) TestUnregisteredMarketplaceHasAnUnknownCurrency() {
	s.record(userInstall(pluginHead))
	result := s.verify()
	s.Equal(HarnessUnprobed, result.Plugin.Status)
	s.Contains(result.Plugin.Reason, "no clone of marketplace magus")
}

func (s *harnessPluginSuite) TestProjectInstallForAnotherCheckoutIsUninstalled() {
	s.record(projectInstall(s.T().TempDir(), pluginHead))
	s.Equal(HarnessPluginUninstalled, s.verify().Plugin.Status)
}

func (s *harnessPluginSuite) TestProjectInstallForThisCheckoutCounts() {
	s.marketplace(pluginHead, `"./mod"`)
	s.record(projectInstall(s.root, pluginHead))
	s.Equal(HarnessVerified, s.verify().Plugin.Status)
}

func (s *harnessPluginSuite) TestLocalSettingsThatTurnThePluginOffAreDisabled() {
	s.marketplace(pluginHead, `"./mod"`)
	s.record(userInstall(pluginHead))
	mergeHarness(s.T(), s.root, "moder")
	s.write(filepath.Join(s.root, ".claude", "settings.local.json"), `{"enabledPlugins": {"magus@magus": false}}`)
	result := s.verifyUnmerged()
	s.Equal(HarnessPluginDisabled, result.Plugin.Status)
	s.Contains(result.Plugin.Reason, ".claude/settings.local.json")
	s.Contains(result.Plugin.Reason, "claude plugin enable magus@magus --scope local")
}

func (s *harnessPluginSuite) TestVersionOneRecordIsUnprobed() {
	s.write(filepath.Join(s.pluginsRoot(), "installed_plugins.json"),
		`{"version": 1, "plugins": {"magus@magus": {"version": "1.0.0"}}}`)
	result := s.verify()
	s.Equal(HarnessUnprobed, result.Plugin.Status)
	s.Contains(result.Plugin.Reason, "version 1")
}

func (s *harnessPluginSuite) TestUnknownInstallScopeIsUnprobed() {
	s.record(`{"scope": "galaxy"}`)
	result := s.verify()
	s.Equal(HarnessUnprobed, result.Plugin.Status)
	s.Contains(result.Plugin.Reason, `"galaxy"`)
}

// TestStoreThatCannotBeReadIsUnprobed: a corrupt store is not "not
// installed". magus cannot tell, and says so.
func (s *harnessPluginSuite) TestStoreThatCannotBeReadIsUnprobed() {
	s.write(filepath.Join(s.pluginsRoot(), "installed_plugins.json"), `{not json`)
	result := s.verify()
	s.Equal(HarnessUnprobed, result.Plugin.Status)
	s.Contains(result.Plugin.Reason, "installed_plugins.json")
}

func (s *harnessPluginSuite) TestNoHostConfigDirSkipsThePlugin() {
	missing := filepath.Join(s.T().TempDir(), "absent")
	s.T().Setenv("CLAUDE_CONFIG_DIR", missing)
	result := s.verify()
	s.Equal(harnessSkipped, result.Plugin.Status)
	s.Contains(result.Plugin.Reason, missing)
	s.False(result.Plugin.Failing())
}

func (s *harnessPluginSuite) TestPluginCacheDirVariableMovesTheStore() {
	pluginsRoot := s.T().TempDir()
	s.T().Setenv("CLAUDE_CODE_PLUGIN_CACHE_DIR", pluginsRoot)
	result := s.verify()
	s.Equal(HarnessPluginUninstalled, result.Plugin.Status)
	s.Contains(result.Plugin.Reason, filepath.Join(pluginsRoot, "installed_plugins.json"))

	s.write(filepath.Join(pluginsRoot, "installed_plugins.json"),
		`{"version": 2, "plugins": {"magus@magus": [{"scope": "user"}]}}`)
	s.Equal(HarnessUnprobed, s.verifyUnmerged().Plugin.Status, "the record there is read; it lacks a commit")
}

func (s *harnessPluginSuite) TestUnmergedSettingsAreNotThePluginsBusiness() {
	result := s.verifyUnmerged()
	s.Empty(result.Plugin.Status)
	s.Empty(result.Plugin.Reason)
}

func (s *harnessPluginSuite) TestSettingsEnablingAnotherPluginAreNotThePluginsBusiness() {
	s.write(filepath.Join(s.root, ".claude", "settings.json"), `{"enabledPlugins": {"other@x": true}}`)
	s.Empty(s.verifyUnmerged().Plugin.Status)
}

func (s *harnessPluginSuite) TestWorkspaceThatTurnsThePluginOffIsNotThePluginsBusiness() {
	s.write(filepath.Join(s.root, ".claude", "settings.json"), `{"enabledPlugins": {"magus@magus": false}}`)
	s.Empty(s.verifyUnmerged().Plugin.Status)
}

// TestInstallLineFollowsTheDescriptor: the install line comes from
// the descriptor's marketplace, not this repository's.
func (s *harnessPluginSuite) TestInstallLineFollowsTheDescriptor() {
	registerHarnessSpell(s.T(), "other-mod", `{
  "api_version": "magus.harness/v1alpha1",
  "id": "other-mod",
  "display": {"name": "Other"},
  "skills": {"paths": []},
  "settings": [
    {"path": ".claude/settings.json", "key": ["extraKnownMarketplaces", "tools"], "value": {"source": {"source": "github", "repo": "acme/tools"}}},
    {"path": ".claude/settings.json", "key": ["enabledPlugins", "lint@tools"], "value": true}
  ]
}`)
	s.record(`{"scope": "user"}`)
	s.write(filepath.Join(s.pluginsRoot(), "known_marketplaces.json"), `{"tools": {}}`)
	mergeHarness(s.T(), s.root, "other-mod")

	result, err := VerifyHarness(untimedProbes(), s.root, "other-mod")
	s.Require().NoError(err)
	s.Equal(HarnessPluginUninstalled, result.Plugin.Status)
	s.Contains(result.Plugin.Reason, "claude plugin install lint@tools")
	s.NotContains(result.Plugin.Reason, "marketplace add")
}

// TestHarnessDescriptorRejectsAMalformedSetting pins that a setting names a key and a value
// inside a workspace file.
func TestHarnessDescriptorRejectsAMalformedSetting(t *testing.T) {
	base := HarnessDescriptor{APIVersion: HarnessAPIVersion, ID: "s", Display: HarnessDisplay{Name: "S"}}
	for name, setting := range map[string]types.Setting{
		"no path":   {Key: []string{"k"}, Value: true},
		"escapes":   {Path: "../x", Key: []string{"k"}, Value: true},
		"no key":    {Path: "x", Value: true},
		"empty key": {Path: "x", Key: []string{"a", ""}, Value: true},
		"no value":  {Path: "x", Key: []string{"k"}},
	} {
		d := base
		d.Settings = []types.Setting{setting}
		assert.Error(t, validateHarnessDescriptor(d), name)
	}
}

// Conformance gates for the agent-host integration files, against the hosts' OWN
// schemas where a host publishes one.
//
// The hook gates in guard_test.go assert that these files exist, are
// embedded in their page, and declare a stance for every decision. None of them
// asks the question a user cares about first: would the host actually LOAD this?
// The agents magusfile named that gap in its own words: "the event SHAPES in the
// fixtures are recorded from each host's documentation, so a host silently renaming
// a field is still invisible here". This is what closes it. A schema is the one
// artifact that catches a rename, because it was written by the host.
//
// Two directions are graded. The CONFIG direction takes every hooks config magus
// ships or embeds and validates it against the host's config schema. The OUTPUT
// direction, in guard_test.go, takes the JSON the shipped sh templates print, rendered
// from the template bodies in those files so it is the real bytes and not a copy, and
// validates it against the host's hook-stdout schema.
//
// Nothing here reaches the network. internal/render/testdata/hosts holds vendored copies and
// records the provenance of each; hack/dev/host-schemas.buzz is what refreshes them.

const hostSchemaDir = repoRoot + "/internal/render/testdata/hosts"

// hostConfigSchema names the schema every hooks config a host reads is graded against.
// A host absent from this map is a host whose config nothing checks, which is the
// state this file exists to end.
var hostConfigSchema = map[string]string{
	"claude-code": "claude-code/settings.schema.json",
	"codex":       "codex/hooks.schema.json",
	"cursor":      "cursor/hooks.schema.json",
}

// hostConfigFile names the config files magus SHIPS for a host, as opposed to the
// blocks its pages embed. Cursor has none: its page tells a reader to write the file.
var hostConfigFile = map[string][]string{
	"claude-code": {dogfoodedHookConfig},
	"codex":       {filepath.Join(hookTemplateDir, "codex-hooks.json")},
	"cursor":      {repoRoot + "/.cursor/hooks.json"},
}

// upstreamConfigDir holds configs the HOST's own people wrote, vendored from
// github.com/cursor/plugins (the advisor, ralph-loop and continual-learning plugins).
//
// Every other input to these schemas is something magus produced, and a schema graded
// only against its author's own output cannot fail: wrong in the same direction as the
// thing it grades, it passes forever. These are the independent half. They exercise
// fields magus never writes -- `loop_limit`, including its null form -- and they are the
// only evidence here that the schema matches what Cursor actually loads rather than what
// magus happens to emit.
//
// Refresh them when Cursor's plugin repository moves; a rejection here is a finding about
// OUR schema, never about their config.
const upstreamConfigDir = hostSchemaDir + "/cursor/upstream-configs"

// hostGuidePage names the page whose embedded JSON configures each host.
var hostGuidePage = map[string]string{
	"claude-code": "claude-code.md",
	"codex":       "codex.md",
	"cursor":      "cursor.md",
}

// jsonCodeBlock matches a fenced json block on a guide page.
var jsonCodeBlock = regexp.MustCompile("(?ms)^```json\r?\n(.*?)^```")

// loadHostSchema reads a vendored schema and prepares it for validation.
func loadHostSchema(t *testing.T, rel string) *jsonschema.Resolved {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(hostSchemaDir, rel))
	require.NoError(t, err, "read the vendored schema %s", rel)
	var schema jsonschema.Schema
	require.NoError(t, codecjson.Unmarshal(raw, &schema), "%s must parse as a JSON Schema", rel)
	// nil loader on purpose: a schema that grew a remote $ref would fail here rather
	// than turn every run of this test into an HTTP request.
	resolved, err := schema.Resolve(nil)
	require.NoError(t, err, "%s must resolve with no loader; a remote $ref would make this test fetch", rel)
	return resolved
}

// decodeJSON unmarshals into the shape jsonschema-go validates.
func decodeJSON(t *testing.T, label, body string) any {
	t.Helper()
	var doc any
	require.NoError(t, codecjson.Unmarshal([]byte(body), &doc), "%s must be valid JSON", label)
	return doc
}

// hooksConfigBlocks returns the fenced json blocks on a page that configure hooks. A
// page may carry JSON for something else (an MCP registration, say), so the selector is
// the presence of a top-level "hooks" key rather than the fence.
func hooksConfigBlocks(t *testing.T, page string) []string {
	t.Helper()
	body, err := os.ReadFile(page)
	require.NoError(t, err, "read %s", page)
	var configs []string
	for _, match := range jsonCodeBlock.FindAllStringSubmatch(string(body), -1) {
		doc, ok := decodeJSON(t, page, match[1]).(map[string]any)
		if !ok {
			continue
		}
		if _, isConfig := doc["hooks"]; isConfig {
			configs = append(configs, match[1])
		}
	}
	return configs
}

// TestShippedHookConfigsValidateAgainstTheirHostSchema grades every hooks config magus
// ships or publishes against the schema its host reads.
//
// The page blocks are covered alongside the files because they are what most readers
// install: a reader copies the block, not the repository's own settings.
func TestShippedHookConfigsValidateAgainstTheirHostSchema(t *testing.T) {
	for host, schemaFile := range hostConfigSchema {
		t.Run(host, func(t *testing.T) {
			schema := loadHostSchema(t, schemaFile)

			var graded int
			for _, file := range hostConfigFile[host] {
				body, err := os.ReadFile(file)
				require.NoError(t, err, "read %s", file)
				require.NoError(t, schema.Validate(decodeJSON(t, file, string(body))),
					"%s is not a config %s would load, per %s", file, host, schemaFile)
				graded++
			}

			page := filepath.Join(hookTemplateDir, hostGuidePage[host])
			for i, block := range hooksConfigBlocks(t, page) {
				require.NoError(t, schema.Validate(decodeJSON(t, page, block)),
					"%s json block %d is not a config %s would load, per %s", page, i, host, schemaFile)
				graded++
			}

			assert.Positive(t, graded,
				"nothing was graded for %s: either its page stopped embedding a hooks config or the\n"+
					"fence stopped saying json, and either way this gate went quiet rather than red", host)
		})
	}
}

// TestCursorSchemaAcceptsCursorsOwnConfigs grades our Cursor schema against configs
// Cursor's own people wrote, which is the only input here magus did not produce.
//
// The sibling test above proves the schema accepts what magus writes. That is compatible
// with the schema being wrong, because magus writes a narrow subset: a rejection of a real
// config is invisible to it. This is the half that catches a schema too strict to load
// what the host actually loads -- the direction a hand transcription fails in, since a
// reader transcribing a validator records the branches they happened to read.
func TestCursorSchemaAcceptsCursorsOwnConfigs(t *testing.T) {
	schema := loadHostSchema(t, hostConfigSchema["cursor"])

	entries, err := os.ReadDir(upstreamConfigDir)
	require.NoError(t, err, "read %s", upstreamConfigDir)
	require.NotEmpty(t, entries,
		"no upstream configs vendored: this gate went quiet rather than red, which is the\n"+
			"failure it exists to prevent")

	for _, entry := range entries {
		file := filepath.Join(upstreamConfigDir, entry.Name())
		body, err := os.ReadFile(file)
		require.NoError(t, err, "read %s", file)
		require.NoError(t, schema.Validate(decodeJSON(t, file, string(body))),
			"%s is a config Cursor ships and our schema rejects it, so the schema is wrong", file)
	}
}

// TestClaudeCodeAndCursorSchemasRejectAnUnknownHookEvent proves the config schemas bite.
//
// A gate that only ever sees valid input cannot tell a strict schema from an empty one,
// and an empty one is exactly what a mis-parsed schema degrades into.
func TestClaudeCodeAndCursorSchemasRejectAnUnknownHookEvent(t *testing.T) {
	cases := map[string]string{
		"claude-code": `{"hooks":{"PreToolUseTypo":[{"hooks":[{"type":"command","command":"true"}]}]}}`,
		"cursor":      `{"version":1,"hooks":{"beforeShellExecutionTypo":[{"command":"true"}]}}`,
	}
	for host, body := range cases {
		t.Run(host, func(t *testing.T) {
			schema := loadHostSchema(t, hostConfigSchema[host])
			assert.Error(t, schema.Validate(decodeJSON(t, host, body)),
				"%s's schema accepted an event name that host has never heard of, so it would\n"+
					"accept a typo in a shipped config too", host)
		})
	}
}

// TestCodexHookEventsAreNamedByItsSchema closes the one hole in Codex's published schema.
//
// Its `hooks` object takes additionalProperties, so `PreToolUseTypo` validates and the
// hook simply never fires, which is the silent failure this whole file exists to
// catch. The schema still NAMES every event Codex supports, so the check magus makes is
// every event it ships is one of those.
func TestCodexHookEventsAreNamedByItsSchema(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(hostSchemaDir, hostConfigSchema["codex"]))
	require.NoError(t, err)

	var schema struct {
		Properties struct {
			Hooks struct {
				Properties map[string]any `json:"properties"`
			} `json:"hooks"`
		} `json:"properties"`
	}
	require.NoError(t, codecjson.Unmarshal(raw, &schema))
	known := schema.Properties.Hooks.Properties
	require.NotEmpty(t, known, "the codex schema must name the events it supports")
	require.NotContains(t, known, "PreToolUseTypo",
		"the event list read out of the schema is the wrong one if a made-up name is in it")

	for _, file := range hostConfigFile["codex"] {
		body, err := os.ReadFile(file)
		require.NoError(t, err, "read %s", file)
		var config struct {
			Hooks map[string]any `json:"hooks"`
		}
		require.NoError(t, codecjson.Unmarshal(body, &config))
		require.NotEmpty(t, config.Hooks, "%s registers no hooks", file)
		for event := range config.Hooks {
			assert.Contains(t, known, event,
				"%s registers %q, which the Codex hooks schema does not name. Codex accepts an\n"+
					"unknown event without complaint and then never fires it, so this is the only\n"+
					"place a rename or a typo can surface.", file, event)
		}
	}
}

// harnessSpellName reads the one identity a harness spell declares, its mgs_getName().
func harnessSpellName(t *testing.T, id string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(repoRoot, "libs", "spell", id, "harness", "spell.buzz"))
	require.NoError(t, err)
	m := regexp.MustCompile(`export fun mgs_getName\(\) > str \{ return "([^"]+)"; \}`).FindSubmatch(body)
	require.NotNil(t, m, "spells/%s/harness declares no mgs_getName", id)
	return string(m[1])
}

// namedGlue matches a hook command that reaches glue which reads its host from the argv.
// rehydrate reads none, and is left out on purpose. proofread-reply picks its output shape
// by host.
var namedGlue = regexp.MustCompile(`magus-(command|path|observe|checkpoint)\.buzz|cursor-hook\.buzz|proofread-reply\.buzz`)

// hookCommands collects every "command" string in a host's hook config.
func hookCommands(t *testing.T, path string) []string {
	t.Helper()
	body, err := os.ReadFile(path)
	require.NoError(t, err)
	var doc any
	require.NoError(t, codecjson.Unmarshal(body, &doc), "parse %s", path)
	var out []string
	var walk func(any)
	walk = func(node any) {
		switch v := node.(type) {
		case map[string]any:
			if cmd, ok := v["command"].(string); ok {
				out = append(out, cmd)
			}
			for _, child := range v {
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	walk(doc)
	return out
}

// TestShippedHostConfigsNameTheirHost pins the host name onto every glue command a shipped
// config carries, as the harness spell's own mgs_getName() renders it. The glue reads the
// host from that argument and nowhere else, and refuses a call without it (MGS3024), so a
// config that lost it would refuse every call; one naming another host would answer in
// that host's dialect. docs/design/judgment/told-never-guessed.md.
func TestShippedHostConfigsNameTheirHost(t *testing.T) {
	for _, tc := range []struct{ id, config string }{
		{"claude-code", filepath.Join(repoRoot, ".claude", "settings.json")},
		{"codex", filepath.Join(repoRoot, ".codex", "hooks.json")},
		{"codex", filepath.Join(hookTemplateDir, "codex-hooks.json")},
		{"cursor", filepath.Join(repoRoot, ".cursor", "hooks.json")},
	} {
		want := "--agent-name " + harnessSpellName(t, tc.id)
		var glue int
		for _, cmd := range hookCommands(t, tc.config) {
			if !namedGlue.MatchString(cmd) {
				continue
			}
			glue++
			assert.Contains(t, cmd, want, "%s: a glue command must name its host", tc.config)
			assert.Equal(t, 1, strings.Count(cmd, "--agent-name"), "%s: one host per command: %s", tc.config, cmd)
			assert.NotContains(t, cmd, "AGENT_NAME=", "%s: the host rides on argv, never in the environment", tc.config)
		}
		assert.NotZero(t, glue, "%s wires no glue this test recognizes; the matcher stopped matching", tc.config)
	}
}

// TestOpenCodePluginNamesTheSpellsHost ties the one host name magus writes by hand, the
// OpenCode plugin's, to the harness spell that declares it. The plugin is TypeScript that
// magus does not render, so this is what keeps the two from drifting apart.
func TestOpenCodePluginNamesTheSpellsHost(t *testing.T) {
	name := harnessSpellName(t, "opencode")
	body, err := os.ReadFile(filepath.Join("..", "..", "internal", "interp", "bindings", "opencode", "plugin.go"))
	require.NoError(t, err)
	named := regexp.MustCompile(`agentName\s*=\s*"([^"]*)"`).FindAllStringSubmatch(string(body), -1)
	require.NotEmpty(t, named, "the plugin declares no agentName; the matcher stopped matching")
	for _, m := range named {
		assert.Equal(t, name, m[1], "opencode-plugin.ts names a host its harness spell does not declare")
	}
}

const agentFileBody = "---\ndescription: \"x\"\n---\n\nbody\n"

func writeAgentHarness(t *testing.T) {
	t.Helper()
	registerHarnessSpell(t, "scribe", fmt.Sprintf(`{
  "api_version": "magus.harness/v1alpha1",
  "id": "scribe",
  "display": {"name": "Scribe"},
  "skills": {"paths": [".agents/skills"]},
  "agents": [
    {"path": ".scribe/agents/magus-scout.md", "content": %s}
  ]
}`, strconvQuote(agentFileBody)))
}

// TestPlanHarnessWritesAgentFilesOnceAndThenNothing pins that a subagent file is a whole file
// the descriptor owns: written when the bytes differ, left alone when they match.
func TestPlanHarnessWritesAgentFilesOnceAndThenNothing(t *testing.T) {
	root := t.TempDir()
	writeAgentHarness(t)

	before, err := VerifyHarness(untimedProbes(), root, "scribe")
	require.NoError(t, err)
	assert.Equal(t, HarnessUncovered, before.Agent.Status)
	assert.Contains(t, before.Agent.Reason, ".scribe/agents/magus-scout.md")

	plan := mergeHarness(t, root, "scribe")
	assert.Equal(t, map[string]types.HarnessFile{
		".scribe/agents/magus-scout.md": {Content: agentFileBody, Changes: []types.HarnessChange{{Op: types.HarnessWrite}}},
	}, plan.Files)

	written, err := os.ReadFile(filepath.Join(root, ".scribe/agents/magus-scout.md"))
	require.NoError(t, err)
	assert.Equal(t, agentFileBody, string(written))
	requireCurrent(t, root, "scribe")

	after, err := VerifyHarness(untimedProbes(), root, "scribe")
	require.NoError(t, err)
	assert.Equal(t, HarnessVerified, after.Agent.Status)
	assert.Empty(t, after.Agent.Reason)
}

// A spell that leaves an agent's model to the host names the person's setting once, however
// many agents share it.
func TestPlanHarnessCarriesEachAgentHintOnce(t *testing.T) {
	root := t.TempDir()
	registerHarnessSpell(t, "scribe", `{
  "api_version": "magus.harness/v1alpha1",
  "id": "scribe",
  "display": {"name": "Scribe"},
  "skills": {"paths": [".agents/skills"]},
  "agents": [
    {"path": ".scribe/agents/a.md", "content": "a\n", "hint": "set scribe.default_model"},
    {"path": ".scribe/agents/b.md", "content": "b\n", "hint": "set scribe.default_model"},
    {"path": ".scribe/agents/c.md", "content": "c\n"}
  ]
}`)
	plan, err := PlanHarness(context.Background(), root, "scribe")
	require.NoError(t, err)
	assert.Equal(t, []string{"set scribe.default_model"}, plan.AgentHints)
}

// TestPlanHarnessRewritesAnEditedAgentFile pins that the descriptor owns the whole file, so a
// local edit is replaced rather than merged.
func TestPlanHarnessRewritesAnEditedAgentFile(t *testing.T) {
	root := t.TempDir()
	writeAgentHarness(t)
	mergeHarness(t, root, "scribe")
	path := filepath.Join(root, ".scribe/agents/magus-scout.md")
	require.NoError(t, os.WriteFile(path, []byte("edited\n"), 0o644))

	plan, err := PlanHarness(context.Background(), root, "scribe")
	require.NoError(t, err)
	file := plan.Files[".scribe/agents/magus-scout.md"]
	assert.True(t, file.Exists)
	assert.Equal(t, agentFileBody, file.Content)
}

func TestHarnessDescriptorWithoutAgentsPlansAndVerifiesNone(t *testing.T) {
	root := t.TempDir()
	registerHarnessSpell(t, "plain", `{
  "api_version": "magus.harness/v1alpha1",
  "id": "plain",
  "display": {"name": "Plain"},
  "skills": {"paths": [".agents/skills"]}
}`)
	requireCurrent(t, root, "plain")
	result, err := VerifyHarness(untimedProbes(), root, "plain")
	require.NoError(t, err)
	assert.Empty(t, result.Agent.Status)
}

func TestHarnessDescriptorRejectsAMalformedAgentFile(t *testing.T) {
	base := HarnessDescriptor{APIVersion: HarnessAPIVersion, ID: "p", Display: HarnessDisplay{Name: "P"}}
	for name, file := range map[string]types.AgentFile{
		"no path":      {Content: "x"},
		"absolute":     {Path: "/etc/agents/a.md", Content: "x"},
		"escapes root": {Path: "../a.md", Content: "x"},
		"no content":   {Path: ".a/agents/a.md"},
	} {
		t.Run(name, func(t *testing.T) {
			d := base
			d.Agents = []types.AgentFile{file}
			assert.Error(t, validateHarnessDescriptor(d))
		})
	}
	ok := base
	ok.Agents = []types.AgentFile{{Path: ".a/agents/a.md", Content: "x"}}
	assert.NoError(t, validateHarnessDescriptor(ok))
}

func foregroundLimits(ms int64) HarnessDescriptor {
	return HarnessDescriptor{Limits: types.Limits{ForegroundMaxMs: ms}}
}

func TestShortestForegroundMaxPicksTheShortestDeclared(t *testing.T) {
	got, ok := ShortestForegroundMax([]HarnessDescriptor{foregroundLimits(600000), {}, foregroundLimits(300000)})

	require.True(t, ok)
	assert.Equal(t, 5*time.Minute, got)
}

func TestShortestForegroundMaxIsFalseWhenNoneDeclaresOne(t *testing.T) {
	_, ok := ShortestForegroundMax([]HarnessDescriptor{{}, foregroundLimits(0)})

	assert.False(t, ok)
}

func TestHarnessRefusesAnUnmarkedReplyCheck(t *testing.T) {
	registerHarnessSpell(t, "replycheck", `{
  "api_version": "magus.harness/v1alpha1",
  "id": "replycheck",
  "display": {"name": "Reply check"},
  "config": {"path": "replycheck/hooks.json"},
  "skills": {"paths": []},
  "managed_entries": [{
    "path": ["hooks", "stop"],
    "entries": [{"command": "magus buzz -s docs/guides/integrations/agents/proofread-reply.buzz -- --agent-name replycheck"}]
  }]
}`)
	_, _, err := LoadHarness(context.Background(), t.TempDir(), "replycheck")

	require.ErrorContains(t, err, "ownership marker",
		"the reply check is a download a person wires on purpose, so a merge never takes it for magus's own")
	assert.False(t, runsAShippedTemplate("magus buzz -s docs/guides/integrations/agents/proofread-reply.buzz -- --agent-name codex"))
	assert.False(t, invokesMagus("magus buzz -s docs/guides/integrations/agents/proofread-reply.buzz"),
		"it judges nothing, so it is not guard coverage")
}

// wiredHook is one command a host config runs, with the matcher it runs under.
type wiredHook struct {
	Matcher, Command string
	LoopLimit        any
}

// wiredOn collects what config runs on event, whether the host nests commands under an
// entry's hooks (Claude Code, Codex) or puts one on the entry itself (Cursor).
func wiredOn(t *testing.T, path, event string) []wiredHook {
	t.Helper()
	body, err := os.ReadFile(path)
	require.NoError(t, err, "read %s", path)
	var doc struct {
		Hooks map[string][]map[string]any `json:"hooks"`
	}
	require.NoError(t, decodeHarnessJSON(body, &doc), "parse %s", path)
	var out []wiredHook
	for _, entry := range doc.Hooks[event] {
		matcher, _ := entry["matcher"].(string)
		if command, ok := entry["command"].(string); ok {
			out = append(out, wiredHook{Matcher: matcher, Command: command, LoopLimit: entry["loop_limit"]})
		}
		nested, _ := entry["hooks"].([]any)
		for _, h := range nested {
			command, _ := h.(map[string]any)["command"].(string)
			out = append(out, wiredHook{Matcher: matcher, Command: command})
		}
	}
	return out
}

func requireWired(t *testing.T, path, event, matcher, script string) wiredHook {
	t.Helper()
	for _, h := range wiredOn(t, path, event) {
		if strings.Contains(h.Command, script) && (matcher == "" || strings.Contains(h.Matcher, matcher)) {
			return h
		}
	}
	require.Failf(t, "not wired", "%s runs no %s on %s (matcher %q)", path, script, event, matcher)
	return wiredHook{}
}

// TestHarnessConfigsWireTheReplyCheckPromptAndSpawnHooks pins what each host's harness
// spell declares for the events that follow a turn: the reply check where the host has a
// stop event, the person's message where it has a prompt event, and the spawn where it names
// the spawn tool. The spell tests pin the same entries from the other side.
func TestHarnessConfigsWirePromptAndSpawnHooksAndLeaveTheReplyCheckToThePerson(t *testing.T) {
	const reply, guard = "proofread-reply.buzz", "magus-command.buzz"

	// Bootstrap installs the canonical guard wiring; a personal reply hook is optional.
	t.Run("claude-code", func(t *testing.T) {
		config := dogfoodedHookConfig
		requireWired(t, config, "Stop", "", guard)
		requireWired(t, config, "UserPromptSubmit", "", guard)
		requireWired(t, config, "PreToolUse", "*", guard)
		requireWired(t, config, "SubagentStop", "", guard)
	})

	for _, config := range hostConfigFile["codex"] {
		t.Run(config, func(t *testing.T) {
			requireWired(t, config, "Stop", "", "magus-checkpoint.buzz")
			for _, h := range wiredOn(t, config, "Stop") {
				assert.NotContains(t, h.Command, reply, "the shipped Codex config leaves the reply check to the person")
			}
			requireWired(t, config, "UserPromptSubmit", "", guard)
			// The catch-all entry judges every tool, the spawn tools among them.
			requireWired(t, config, "PreToolUse", "*", guard)
			requireWired(t, config, "PostToolUse", "collaborationspawn_agent", guard)
			requireWired(t, config, "SubagentStart", "", "magus-rehydrate.buzz")
			requireWired(t, config, "SubagentStop", "", guard)
			for _, event := range []string{"Stop", "UserPromptSubmit", "PreToolUse", "PostToolUse", "SubagentStart", "SubagentStop"} {
				for _, h := range wiredOn(t, config, event) {
					assert.NotContains(t, h.Command, "--observes-skill-loads",
						"Codex documents no hook on a skill load, so a rule that requires one would deny forever")
				}
			}
		})
	}

	t.Run("cursor", func(t *testing.T) {
		config := hostConfigFile["cursor"][0]
		requireWired(t, config, "stop", "", "cursor-hook.buzz")
		requireWired(t, config, "beforeSubmitPrompt", "", "cursor-hook.buzz")
		// The catch-all entry judges every tool, Task and Shell among them.
		requireWired(t, config, "preToolUse", "*", "cursor-hook.buzz")
		requireWired(t, config, "postToolUseFailure", "Shell", "cursor-hook.buzz")
		for _, event := range []string{"preToolUse", "postToolUse", "postToolUseFailure"} {
			for _, h := range wiredOn(t, config, event) {
				// Harness-owned entries trail " # magus:harness"; that is not an argument.
				cmd := strings.TrimSuffix(strings.TrimSpace(h.Command), harnessOwnedMarker)
				assert.True(t, strings.HasSuffix(cmd, " -- --agent-name cursor"),
					"the host name is the one argument; the spell says skill loads are seen: %s", h.Command)
			}
		}
		requireWired(t, config, "subagentStop", "", "cursor-hook.buzz")
	})
}

// TestHarnessScoutIsReadOnlyByConfigWhereTheHostHasAKnob pins that the scout's read-only promise is
// a setting each host enforces, and not only a sentence in its instructions.
func TestHarnessScoutIsReadOnlyByConfigWhereTheHostHasAKnob(t *testing.T) {
	read := func(rel string) string {
		body, err := os.ReadFile(filepath.Join(repoRoot, rel))
		require.NoError(t, err, rel)
		return string(body)
	}
	assert.NotContains(t, read(".codex/agents/magus-scout.toml"), "sandbox_mode", "Codex ignores a sandbox in an agent file")
	assert.Contains(t, read(".cursor/agents/magus-scout.md"), "\nreadonly: true\n")
	assert.Contains(t, read(".opencode/agents/magus-scout.md"), "\npermission:\n  edit: deny\n")
	assert.Contains(t, read(".claude/agents/magus-scout.md"), "\ndisallowedTools: Write, Edit, MultiEdit, NotebookEdit, mcp__ccd_host__sync_with_base_branch, mcp__ccd_host__clean_up_worktrees, mcp__ccd_host__discard_kept_worktree\n")
	assert.NotContains(t, read(".opencode/agents/magus-scout.md"), "bash:",
		"the scout runs read-only magus commands, so bash stays at the session's setting")
}

// The hooks a spell lists are checked against the entries it renders; a harness with no
// config path has no entries, and says the check was skipped rather than passing it.
func TestVerifyHarnessHooksHoldsTheHookListToTheEntries(t *testing.T) {
	check := types.HookCommand{Event: "PostToolUse", Matcher: "Write", Script: "magus-buzz-check", Flags: []string{"--agent-name", "h"}}
	entries := []types.ManagedEntries{{Path: []string{"hooks", "PostToolUse"}, Entries: []map[string]any{{
		"matcher": "Write",
		"hooks":   []any{map[string]any{"command": "magus buzz -s docs/guides/integrations/agents/magus-buzz-check.buzz -- --agent-name h"}},
	}}}}
	wired := HarnessDescriptor{ID: "h", Config: types.HarnessConfig{Path: "h.json"}, ManagedEntries: entries, Hooks: []types.HookCommand{check}}
	assert.Equal(t, HarnessCheck{Status: HarnessVerified}, verifyHarnessHooks(wired))

	drifted := wired
	drifted.Hooks = []types.HookCommand{check, {Event: "Stop", Script: "magus-checkpoint"}}
	got := verifyHarnessHooks(drifted)
	assert.Equal(t, HarnessInvalid, got.Status)
	assert.Contains(t, got.Reason, "a Stop hook (no matcher) running magus-checkpoint.buzz")

	skillsOnly := HarnessDescriptor{ID: "opencode", Hooks: []types.HookCommand{check}}
	got = verifyHarnessHooks(skillsOnly)
	assert.Equal(t, HarnessCheck{Status: harnessSkipped, Reason: "skipped: opencode declares no config path"}, got)
	assert.False(t, got.Failing(), "a skipped check did not run, so it fails nothing")

	assert.Equal(t, HarnessCheck{}, verifyHarnessHooks(HarnessDescriptor{ID: "none"}), "no hooks, nothing to check")
}

type entriesRunHookSuite struct{ suite.Suite }

func TestEntriesRunHookSuite(t *testing.T) {
	suite.Run(t, new(entriesRunHookSuite))
}

func (s *entriesRunHookSuite) entries(command string) []types.ManagedEntries {
	return []types.ManagedEntries{{Path: []string{"hooks", "PostToolUse"}, Entries: []map[string]any{{
		"matcher": "Bash",
		"hooks":   []any{map[string]any{"command": command}},
	}}}}
}

func (s *entriesRunHookSuite) TestAHarnessOwnedMarkerAfterTheInvocationStillMatches() {
	hook := types.HookCommand{Event: "PostToolUse", Matcher: "Bash", Script: "magus-duration", Flags: []string{"--agent-name", "h"}}
	command := "magus buzz -s hooks/magus-duration.buzz -- --agent-name h" + harnessOwnedMarker
	s.True(entriesRunHook(s.entries(command), hook))
}

func (s *entriesRunHookSuite) TestAnotherScriptDoesNotMatch() {
	hook := types.HookCommand{Event: "PostToolUse", Matcher: "Bash", Script: "magus-duration"}
	s.False(entriesRunHook(s.entries("magus buzz -s hooks/magus-observe.buzz"+harnessOwnedMarker), hook))
}
