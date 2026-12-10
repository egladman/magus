package jobs

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// regeneratedWorkspace is a flag registry the root project and a docs project both
// generate from, the shape that sent a worker into a manpage outside its write paths.
func regeneratedWorkspace(t *testing.T) (string, []*types.Project) {
	t.Helper()
	root := t.TempDir()
	for _, rel := range []string{
		"cli/registry.go",
		"cli/testdata/api.lock",
		"cmd/main.go",
		"cmd/gen/flags.go",
		"docs/manpage/magus-shell.md",
		"docs/rules/guard.md",
		"docs/site/page.buzz",
	} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(rel), 0o644))
	}
	projects := []*types.Project{
		{
			Path:    ".",
			Sources: types.MustParseGlobs("**/*.go"),
			TargetInputs: map[string][]types.InputRef{
				"man-generate":    {{Glob: "cli/**/*.go"}},
				"config-generate": {{Glob: "**/*.go"}},
				"test":            {{Glob: "**/*.go"}},
			},
			TargetOutputs: map[string][]types.OutputRef{
				"man-generate":    {{Glob: "cli/testdata/api.lock"}},
				"config-generate": {{Glob: "cmd/gen/*.go"}},
				"test":            {{Glob: "coverage/*.lcov"}},
				"types-generate":  {{Glob: "types/gen.go"}},
			},
		},
		{
			Path:    "docs",
			Sources: types.MustParseGlobs("**/*.md"),
			TargetInputs: map[string][]types.InputRef{
				"content-generate": {{Project: ".", Glob: "cli/**/*.go"}},
				"site-generate":    {{Glob: "site/*.buzz"}},
			},
			TargetOutputs: map[string][]types.OutputRef{
				"content-generate": {{Glob: "manpage/*.md"}, {Glob: "rules/*.md"}},
				"site-generate":    {{Glob: "gen/**"}},
			},
		},
	}
	return root, projects
}

func TestRegeneratedOutsideNamesInPlaceUpdates(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	for _, rel := range []string{"design/a.md", "design/b.md", "design.md"} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(rel), 0o644))
	}
	projects := []*types.Project{{
		Path:          "docs",
		Sources:       types.MustParseGlobs("**/*.md"),
		TargetInputs:  map[string][]types.InputRef{"index-generate": {{Glob: "design/**/*.md"}}},
		TargetUpdates: map[string][]types.UpdateRef{"index-generate": {{Glob: "design.md"}}},
	}}
	row := job.Job{Paths: job.Paths{Write: []string{"docs/design/a.md"}}}

	got := RegeneratedOutside(root, row, projects, nil)
	assert.Equal(t, []RegeneratedOutput{{Output: "docs/design.md", Target: "docs:index-generate", Source: "docs/design/**/*.md", InPlace: true}}, got)
	assert.Equal(t, []string{
		"docs/design.md (docs:index-generate, rewrites in place)",
		"never hand-edit them: regenerate them with their target. `job wait` notes one in the diff instead of refusing it, and the integrator regenerates it again; unstage what the target named beside one writes",
	}, regeneratedLines(got))
	assert.Contains(t, regeneratedProblems(got)[0].Message, "rewrites docs/design.md in place")

	row.Paths.Write = append(row.Paths.Write, "docs/design.md")
	assert.Empty(t, RegeneratedOutside(root, row, projects, nil), "a write path covering the file settles it")
}

func ignoresCoverage(paths []string) ([]string, error) {
	var out []string
	for _, p := range paths {
		if strings.HasPrefix(p, "coverage/") {
			out = append(out, p)
		}
	}
	return out, nil
}

func TestRegeneratedOutside(t *testing.T) {
	t.Parallel()

	manpage := RegeneratedOutput{Output: "docs/manpage/*.md", Target: "docs:content-generate", Source: "cli/**/*.go"}
	apiLock := RegeneratedOutput{Output: "cli/testdata/api.lock", Target: ".:man-generate", Source: "cli/**/*.go"}
	cliFlags := RegeneratedOutput{Output: "cmd/gen/*.go", Target: ".:config-generate", Source: "**/*.go"}
	coverage := RegeneratedOutput{Output: "coverage/*.lcov", Target: ".:test", Source: "**/*.go"}
	typesGen := RegeneratedOutput{Output: "types/gen.go", Target: ".:types-generate", Source: "**/*.go"}

	tests := []struct {
		name    string
		row     job.Job
		ignored func([]string) ([]string, error)
		want    []RegeneratedOutput
	}{
		{
			name:    "outputs outside the paths, most specific read first, project baseline last, ignored dropped",
			row:     job.Job{Paths: job.Paths{Write: []string{"cmd/*.go", "cli/*.go", "docs/rules/*.md"}}},
			ignored: ignoresCoverage,
			want:    []RegeneratedOutput{apiLock, manpage, cliFlags, typesGen},
		},
		{
			name: "no ignore answer drops nothing",
			row:  job.Job{Paths: job.Paths{Write: []string{"cmd/*.go", "cli/*.go", "docs/rules/*.md"}}},
			want: []RegeneratedOutput{apiLock, manpage, cliFlags, coverage, typesGen},
		},
		{
			name:    "a literal path the job will create counts as written",
			row:     job.Job{Paths: job.Paths{Write: []string{"cli/shell_flags.go"}}},
			ignored: ignoresCoverage,
			want: []RegeneratedOutput{
				apiLock,
				manpage,
				{Output: "docs/rules/*.md", Target: "docs:content-generate", Source: "cli/**/*.go"},
				cliFlags,
				typesGen,
			},
		},
		{
			name:    "a deny path takes an output back out of a covering write path",
			row:     job.Job{Paths: job.Paths{Write: []string{"docs/**", "cli/registry.go"}, Deny: []string{"docs/manpage/*.md"}}},
			ignored: ignoresCoverage,
			want:    []RegeneratedOutput{apiLock, manpage, cliFlags, typesGen},
		},
		{
			name:    "sources outside the paths name nothing",
			row:     job.Job{Paths: job.Paths{Write: []string{"docs/rules/guard.md"}}},
			ignored: ignoresCoverage,
		},
		{
			name: "a read-only row writes nothing",
			row:  job.Job{ReadOnly: true},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, projects := regeneratedWorkspace(t)
			assert.Equal(t, tc.want, RegeneratedOutside(root, tc.row, projects, tc.ignored))
		})
	}
}

// The text lists outputs in rank order up to the cap, counts the rest with the targets
// behind them, and ends with who regenerates them.
// An output's ignore probe stands on its first outputProbeLimit files, skipping excluded
// ones, found within outputProbeDirs directories, and on the pattern itself when that
// finds none: matching every file of a generated tree walked thousands on every fork and
// describe that listed it.
func TestOutputProbesStopAtTheLimit(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	for i := range outputProbeLimit * 3 {
		path := filepath.Join(root, "gen", fmt.Sprintf("d%d", i%4), fmt.Sprintf("f%03d.md", i))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, nil, 0o644))
	}
	probes := outputProbes(root, types.Glob{Pattern: "gen/**/*.md"})
	assert.Len(t, probes, outputProbeLimit)
	for _, p := range probes {
		assert.True(t, strings.HasPrefix(p, "gen/d"), p)
	}
	assert.NotContains(t, outputProbes(root, types.Glob{Pattern: "gen/**/*.md", Except: []string{"gen/d0"}}), "gen/d0/f000.md")
	assert.Equal(t, []string{"none/**"}, outputProbes(root, types.Glob{Pattern: "none/**"}))

	wide := t.TempDir()
	for i := range outputProbeDirs + 4 {
		require.NoError(t, os.MkdirAll(filepath.Join(wide, fmt.Sprintf("d%03d", i)), 0o755))
	}
	require.NoError(t, os.MkdirAll(filepath.Join(wide, "zz"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(wide, "zz", "late.md"), nil, 0o644))
	assert.Equal(t, []string{"**/*.md"}, outputProbes(wide, types.Glob{Pattern: "**/*.md"}),
		"a walk past outputProbeDirs directories stops and the pattern stands for the output")
	assert.Equal(t, []string{"zz/late.md"}, outputProbes(wide, types.Glob{Pattern: "zz/*.md"}))
}

func TestRenderRegeneratedCapsTheListing(t *testing.T) {
	t.Parallel()

	var outputs []RegeneratedOutput
	for i := range RegeneratedLimit {
		outputs = append(outputs, RegeneratedOutput{Output: fmt.Sprintf("docs/ref/%d.md", i), Target: "docs:content-generate", Source: "cli/**/*.go"})
	}
	outputs = append(outputs,
		RegeneratedOutput{Output: "cli/api.lock", Target: ".:man-generate", Source: "cli/**/*.go"},
		RegeneratedOutput{Output: "manpage/*.1", Target: ".:man-generate", Source: "cli/**/*.go"},
		RegeneratedOutput{Output: "MAGUS.md", Target: ".:index-generate", Source: "**/*.go"},
	)
	var b strings.Builder
	renderRegenerated(&b, outputs)

	want := "regenerated outside the write paths, from sources inside them\n"
	for i := range RegeneratedLimit {
		want += fmt.Sprintf("  docs/ref/%d.md (docs:content-generate)\n", i)
	}
	want += "  and 3 more from 2 target(s); -o json lists every one\n" +
		"  never hand-edit them: regenerate them with their target. `job wait` notes one in the diff instead of refusing it, and the integrator regenerates it again; unstage what the target named beside one writes\n"
	assert.Equal(t, want, b.String())

	b.Reset()
	renderRegenerated(&b, nil)
	assert.Empty(t, b.String(), "nothing to say prints nothing")
}

func TestWaitNotesARegeneratedOutputInTheDiff(t *testing.T) {
	t.Parallel()

	row := acceptRow()
	rep := passingResult()
	rep.ChangedPaths = append(rep.ChangedPaths, "gen/ledger/a.svg")

	bare := verifyClaim(row, rep, passingRun, nil)
	assert.False(t, bare.Verified)
	assert.Contains(t, strings.Join(bare.Violations, "\n"), "gen/ledger/a.svg")

	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "internal/ledger"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "internal/ledger/report.go"), nil, 0o644))
	seen := claimed(rep)
	seen.Regenerated = RegeneratedDelivered(root, row, seen.Changed, Workspace{Projects: []*types.Project{{
		Path:          ".",
		TargetInputs:  map[string][]types.InputRef{"diagrams": {{Glob: "internal/ledger/*.go"}}},
		TargetOutputs: map[string][]types.OutputRef{"diagrams": {{Glob: "gen/ledger/*.svg"}}},
		TargetUpdates: map[string][]types.UpdateRef{"fmt": {{Glob: "internal/ledger/*.go"}}},
	}}})
	got := VerifyGates(row, rep, passingRun, nil, nil, seen)
	require.True(t, got.Verified, "%v", got.Violations)
	assert.Contains(t, strings.Join(got.Notes, "\n"), ".:diagrams")
}

func TestWaitStillRefusesAnInPlaceUpdateOutsideTheWritePaths(t *testing.T) {
	t.Parallel()

	row := acceptRow()
	row.Paths.Write = []string{"cmd/magus/ledger.go"}
	rep := passingResult()
	rep.ChangedPaths = []string{"cmd/magus/ledger.go", "internal/ledger/b.go"}
	seen := claimed(rep)
	seen.Regenerated = RegeneratedDelivered(t.TempDir(), row, seen.Changed, Workspace{Projects: []*types.Project{{
		Path:          ".",
		Sources:       []types.Glob{{Pattern: "cmd/magus/*.go"}},
		TargetUpdates: map[string][]types.UpdateRef{"fmt": {{Glob: "internal/ledger/*.go"}}},
	}}})
	got := VerifyGates(row, rep, passingRun, nil, nil, seen)
	assert.False(t, got.Verified)
	assert.Contains(t, strings.Join(got.Violations, "\n"), "internal/ledger/b.go")
}
