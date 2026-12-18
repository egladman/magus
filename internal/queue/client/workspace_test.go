package client

import (
	"maps"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/internal/queue"
	"github.com/egladman/magus/internal/queue/types"
	"github.com/egladman/magus/internal/sandbox"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/libs/testkit"
)

func TestWorkspaceAnswersFromTheProjectGraph(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	ws.WriteTree(map[string]string{
		"magusfile.buzz": "", "api/magusfile.buzz": "", "web/magusfile.buzz": "", "api/main.go": "package main\n",
	})
	root := ws.Root()
	w, err := OpenWorkspace(t.Context(), root, "ci")
	require.NoError(t, err)
	t.Cleanup(func() { _ = w.Close() })
	c := types.Change{ID: "1"}

	affected, unboundedBy, err := w.Affected(t.Context(), c, []string{"api/main.go"})
	require.NoError(t, err)
	assert.Equal(t, []string{"api"}, affected)
	assert.Empty(t, unboundedBy, "a source edit is a proof")

	_, unboundedBy, err = w.Affected(t.Context(), c, []string{"api/main.go", "api/magusfile.buzz"})
	require.NoError(t, err)
	assert.Contains(t, unboundedBy, "api/magusfile.buzz", "an edit to the declarations is not")

	affected, unboundedBy, err = w.Affected(t.Context(), c, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{}, affected, "a change touching nothing reaches nothing")
	assert.Empty(t, unboundedBy)

	all, err := w.AllUnits(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"--all"}, all, "magus run reads --all as every project")
}

// A confined hook re-executes this binary, and TestMain would drop the variables its
// launcher reads.
func init() { sandbox.MaybeLaunch() }

// A change whose reach is no proof has its regeneration and its gate run on the
// workspace's own name for every project.
func TestAChangeReachingEveryProjectIsValidatedOnTheWorkspacesAnswer(t *testing.T) {
	repo := testkit.NewRepository(t, map[string]string{
		"magusfile.buzz":     "",
		"api/magusfile.buzz": "import \"magus\";\nmagus\\project({\"outputs\": [\"gen/**\"]});\n",
		"api/gen/units.txt":  "stale\n",
	})
	root, base := repo.Root(), repo.Head()
	repo.Git("remote", "add", "origin", root)
	repo.Git("switch", "-q", "-c", "topic")
	head := repo.Commit("topic", map[string]string{"magusfile.buzz": "// edited\n", "api/gen/units.txt": "edited\n"})
	repo.Git("switch", "-q", "main")

	w, err := OpenWorkspace(t.Context(), root, "ci")
	require.NoError(t, err)
	t.Cleanup(func() { _ = w.Close() })
	drv, err := OpenVCS(t.Context(), root, "git", "origin")
	require.NoError(t, err)
	c := types.Change{ID: "1", Head: head, Ref: "refs/heads/topic", Base: "main", Method: types.MethodSquash}
	c.Affected, c.UnboundedBy, err = w.Affected(t.Context(), c, []string{"magusfile.buzz", "api/gen/units.txt"})
	require.NoError(t, err)
	require.NotEmpty(t, c.UnboundedBy)

	gate := queue.Command{"sh", "-c", "test \"$(cat api/gen/units.txt)\" = \"$*\"", "gate"}
	out, err := queue.CreateVerdictStream(filepath.Join(t.TempDir(), "verdicts.jsonl"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = out.Close() })
	v, err := queue.NewValidator(drv, queue.Clone{Root: root, Remote: "origin"}, queue.CommandGate(gate, queue.HookEnv{}, nil), out, w, t.TempDir())
	require.NoError(t, err)
	v.Regenerate = queue.CommandRegenerate(queue.Command{"sh", "-c", "echo \"$*\" > api/gen/units.txt", "regenerate"}, queue.HookEnv{}, nil)
	require.NoError(t, v.Run(t.Context(), types.Plan{Schema: types.SchemaPlan, Base: "main", BaseCommit: base, CommitDate: time.Unix(1, 0).UTC(), Depth: 1, Partitions: [][]types.Change{{c}}}))

	got := out.Verdicts()
	require.Len(t, got, 1)
	assert.Equal(t, types.DecisionMerge, got[0].Decision, got[0].Reason)
	assert.Equal(t, append(slices.Clone(gate), "--all"), queue.Command(got[0].Argv))
}

// Generated means declared as an output. The generating project's own sources are code
// its regeneration runs, whatever their extension, and so is anything that reaches it
// through the project graph; an edit to the declarations proves nothing.
func TestWorkspaceSaysWhatIsGeneratedAndWhatItsRegenerationRuns(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	ws.WriteTree(map[string]string{
		"magusfile.buzz":     "",
		"api/magusfile.buzz": "import \"magus\";\nmagus\\project({\"outputs\": [\"gen/**\"]});\n",
		"web/magusfile.buzz": "", "api/main.go": "package main\n", "api/gen/out.go": "package gen\n",
		"api/notes.md": "notes\n", "api/CMakeLists.txt": "project(api)\n", "api/requirements.txt": "requests\n",
		"web/notes.md": "notes\n", "web/app.go": "package web\n", "vendor/blob.go": "package blob\n",
	})
	root := ws.Root()
	w, err := OpenWorkspace(t.Context(), root, "ci")
	require.NoError(t, err)
	t.Cleanup(func() { _ = w.Close() })

	out, err := w.Classify(t.Context(), []string{"api/gen/out.go", "api/main.go", "vendor/blob.go"})
	require.NoError(t, err)
	assert.Equal(t, map[string]types.Writes{"api/gen/out.go": {Output: true}}, out, "an undeclared file is source, whatever marks it")

	g, err := w.Generation(t.Context(), []string{"api/gen/out.go"}, []string{"web/notes.md", "web/app.go"})
	require.NoError(t, err)
	assert.Equal(t, types.Generation{Units: []string{"api"}}, g, "another project's document and code prove it")

	g, err = w.Generation(t.Context(), []string{"api/gen/out.go"}, []string{"api/main.go", "web/app.go"})
	require.NoError(t, err)
	assert.Equal(t, []string{"api/main.go"}, g.Code)

	// No extension makes a file data: CMakeLists.txt and requirements.txt are code to
	// the tools that read them, and a generator may run what a document holds.
	g, err = w.Generation(t.Context(), []string{"api/gen/out.go"}, []string{"api/CMakeLists.txt", "api/notes.md", "api/requirements.txt", "web/app.go"})
	require.NoError(t, err)
	assert.Equal(t, []string{"api/CMakeLists.txt", "api/notes.md", "api/requirements.txt"}, g.Code, "the generating project's files, whatever their extension")

	g, err = w.Generation(t.Context(), []string{"api/gen/out.go"}, []string{"web/magusfile.buzz"})
	require.NoError(t, err)
	assert.NotEmpty(t, g.Unbounded, "a declaration edit is never a proof")

	g, err = w.Generation(t.Context(), []string{"vendor/blob.go"}, nil)
	require.NoError(t, err)
	assert.Equal(t, "no project declares vendor/blob.go as its output", g.Unbounded)
}

// An in-place update is the regeneration's to write only when a target the regeneration
// runs declares it: a formatter's claim on every Go file must not open them all to it.
// magus rewrites the file it maintains whatever anyone declares.
func TestWorkspaceClassifyCountsOnlyTheRegenerationsUpdates(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	ws.WriteTree(map[string]string{
		"magusfile.buzz": "",
		"api/magusfile.buzz": `import "magus";
export fun generate(ctx: magus\Context, args: [str]) > void {
    ctx.needs(stamp);
}
export fun stamp(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["README.md"], editsExistingSource: true);
}
export fun format(ctx: magus\Context, args: [str]) > void {
    ctx.writesFiles(["**/*.go"], editsExistingSource: true);
}
`,
		"api/README.md": "# api\n", "api/main.go": "package main\n",
	})
	root := ws.Root()
	paths := []string{"api/README.md", "api/main.go", ".gitattributes"}
	for name, tc := range map[string]struct {
		opts []WorkspaceOption
		want map[string]types.Writes
	}{
		"generate's closure by default": {want: map[string]types.Writes{"api/README.md": {Updated: true}, ".gitattributes": {Maintained: true}}},
		"the named regeneration target": {opts: []WorkspaceOption{WithRegenerateTarget("format")},
			want: map[string]types.Writes{"api/main.go": {Updated: true}, ".gitattributes": {Maintained: true}}},
	} {
		t.Run(name, func(t *testing.T) {
			w, err := OpenWorkspace(t.Context(), root, "ci", tc.opts...)
			require.NoError(t, err)
			t.Cleanup(func() { _ = w.Close() })
			got, err := w.Classify(t.Context(), paths)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// A merge is allowed by magus's change classifier: prose by the built-in markdown globs,
// code only where a project's merge_low_risk opts it in.
func TestWorkspaceAutoResolvableIsTheChangeClassifier(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	ws.WriteTree(map[string]string{
		"magusfile.buzz":     "",
		"api/magusfile.buzz": "import \"magus\";\nmagus\\project({\"merge_low_risk\": [\"fixtures/**\"]});\n",
	})
	root := ws.Root()
	w, err := OpenWorkspace(t.Context(), root, "ci")
	require.NoError(t, err)
	t.Cleanup(func() { _ = w.Close() })
	for path, want := range map[string]struct {
		verdict string
		ok      bool
	}{
		"CHANGELOG.md":        {`CHANGELOG.md: prose (matches "**/*.md" (built-in default))`, true},
		"api/fixtures/a.json": {`api/fixtures/a.json: code (matches "fixtures/**" (merge_low_risk of project api))`, true},
		"api/handler.json":    {"api/handler.json: code (no comment syntax is declared for this language; classified as code)", false},
	} {
		verdict, ok, err := w.AutoResolvable(t.Context(), path, []byte("a\n"), []byte("a\nb\n"))
		require.NoError(t, err)
		assert.Equal(t, want.ok, ok, path)
		assert.Equal(t, want.verdict, verdict, path)
	}
}

// An edit gets the tier of magus's change classifier: generated by a declared output,
// prose by the built-in markdown globs, and code for whatever no spell declares comments
// for.
func TestWorkspaceClassifyEditIsTheChangeClassifier(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	ws.WriteTree(map[string]string{
		"magusfile.buzz":     "",
		"api/magusfile.buzz": "import \"magus\";\nmagus\\project({\"outputs\": [\"gen/**\"]});\n",
	})
	root := ws.Root()
	w, err := OpenWorkspace(t.Context(), root, "ci")
	require.NoError(t, err)
	t.Cleanup(func() { _ = w.Close() })
	for path, want := range map[string]types.ClassifiedPath{
		"api/gen/out.json":        {Tier: types.CarryGenerated, Why: "a declared output glob claims it"},
		"changes/unreleased/a.md": {Tier: types.CarryProse, Why: `matches "**/*.md" (built-in default)`},
		"api/handler.json":        {Tier: types.CarryCode, Why: "no comment syntax is declared for this language; classified as code"},
	} {
		got, err := w.ClassifyEdit(t.Context(), path, nil, []byte("a\n"))
		require.NoError(t, err)
		want.Path = path
		assert.Equal(t, want, got)
	}
}

// The hooks get the grants of the spells the base's projects resolved, not of every
// spell this magus has registered, and each target's own.
func TestWorkspaceSandboxesAreTheResolvedSpellsAndTheTargets(t *testing.T) {
	ws := testkit.NewWorkspace(t)
	ws.WriteTree(map[string]string{
		"magusfile.buzz": "",
		"api/magusfile.buzz": "import \"magus\";\nimport \"magus/spell/go\";\nmagus\\project({\"spells\": [go], \"targets\": {\n" +
			"    \"go-test\": {\"sandbox\": {\"allow\": [{\"path\": \"/proc\", \"mode\": \"ro\"}]}},\n}});\n",
		"api/go.mod":  "module example.com/api\n\ngo 1.25\n",
		"api/main.go": "package main\n",
	})
	root := ws.Root()
	w, err := OpenWorkspace(t.Context(), root, "ci")
	require.NoError(t, err)
	t.Cleanup(func() { _ = w.Close() })

	got := w.Sandboxes()
	assert.Equal(t, []string{"api:go-test", "go"}, slices.Sorted(maps.Keys(got)))
	assert.Equal(t, spell.Sandbox{Allow: []spell.SandboxAllow{{Path: "/proc", Mode: spell.SandboxAccessRO}}}, got["api:go-test"])
}

func TestOpenWorkspaceNeedsATarget(t *testing.T) {
	_, err := OpenWorkspace(t.Context(), t.TempDir(), "")
	require.Error(t, err)
	_, err = OpenWorkspace(t.Context(), t.TempDir(), "ci", WithRegenerateTarget(""))
	require.EqualError(t, err, "workspace needs the target the queue's regeneration runs")
}
