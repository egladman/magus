package guard_test //nolint:testpairing // in-package would close a cycle: the root package imports internal/guard

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/egladman/magus"
	"github.com/egladman/magus/internal/guard"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// The rule tests in package guard open real workspaces, which only the root package can do,
// and the root package imports this one. An external test package may import both.
func init() {
	guard.WorkspaceInspect = func(ctx context.Context, root string) (types.WorkspaceRepository, error) {
		return magus.Inspect(ctx, root, magus.WithSpawnRule(tier.Ceiling))
	}
	guard.WorkspaceCacheDir = func(root string) (string, error) { return magus.ResolveCacheDir(root) }
}

const shellAndCommandRules = `import "magus";

magus\guard.shell({"name": "no-frobnicate", "decision": "deny", "program": "frobnicate", "reason": "Not here."});

magus\guard.command(fun (req: CommandRequest) > GuardVerdict {
    return magus\guard.defer();
});
`

// The builder hands Judge every rule the root magusfile registers, with the approved side
// beside it, and returns the rules for a caller that records where they came from.
func TestNewDependenciesLoadsTheWorkspaceRules(t *testing.T) {
	testkit.Isolate(t)
	repo := testkit.NewRepository(t, map[string]string{"magus.yaml": "{}\n", "magusfile.buzz": shellAndCommandRules})

	deps, rules := guard.NewDependencies(t.Context(), guard.Wiring{Root: repo.Root()})
	require.NotNil(t, rules)
	require.NoError(t, deps.LoadFailure)
	require.Len(t, deps.ShellRules, 1)
	assert.Equal(t, "no-frobnicate", deps.ShellRules[0].Name)
	assert.NotNil(t, deps.CommandRule)
	assert.NotNil(t, deps.ApprovedCommandRule)
	require.NotNil(t, deps.Policy)
	files := deps.Policy().Files
	require.Len(t, files, 1, "the root magusfile is the one source the rules came from")
	assert.Equal(t, "magusfile.buzz", filepath.Base(files[0]))
	assert.NotEmpty(t, deps.Builtins, "the light level sets rules")
	assert.Len(t, rules.Policy().Sources, 1)
}

// A working tree that does not load is reported, not read as "no rules": the failure rides
// on the dependencies and the approved sources still judge.
func TestNewDependenciesReportsAMagusfileThatDoesNotLoad(t *testing.T) {
	testkit.Isolate(t)
	repo := testkit.NewRepository(t, map[string]string{"magus.yaml": "{}\n", "magusfile.buzz": shellAndCommandRules})
	repo.Magusfile("import \"magus\";\n\nmagus\\guard.shell(\n")

	deps, rules := guard.NewDependencies(t.Context(), guard.Wiring{Root: repo.Root()})
	assert.Nil(t, rules)
	require.Error(t, deps.LoadFailure)
	assert.Nil(t, deps.CommandRule)
	assert.NotNil(t, deps.ApprovedCommandRule, "the committed rule still judges")
	assert.NotNil(t, deps.ApprovedSpawnRule)
	assert.NotNil(t, deps.ApprovedWriteRule)
}

// Outside a workspace only the compiled rules judge, and nothing failed.
func TestNewDependenciesOutsideAWorkspace(t *testing.T) {
	deps, rules := guard.NewDependencies(t.Context(), guard.Wiring{})
	assert.Nil(t, rules)
	require.NoError(t, deps.LoadFailure)
	assert.Nil(t, deps.ApprovedCommandRule)
	assert.Nil(t, deps.Policy)
	assert.NotNil(t, deps.Spells, "the raw-tool rule still has the spell catalog")
}

// approvedSpellSuite commits a magusfile that imports the workspace spell at a/x, for the
// approved load to resolve while the working tree differs.
type approvedSpellSuite struct {
	suite.Suite
	repo *testkit.Repo
}

func TestApprovedSpell(t *testing.T) {
	suite.Run(t, new(approvedSpellSuite))
}

func importingRules(spellPath string) string {
	return fmt.Sprintf(`import "magus";
import %q as x;
%s`, spellPath, strings.TrimPrefix(shellAndCommandRules, "import \"magus\";\n"))
}

func (s *approvedSpellSuite) SetupTest() {
	testkit.Isolate(s.T())
	s.repo = testkit.NewRepository(s.T(), map[string]string{
		"magus.yaml":     "{}\n",
		"magusfile.buzz": importingRules("a/x"),
		"a/x/spell.buzz": `export fun mgs_getName() > str { return "approvedguardspell"; }` + "\n",
	})
}

// A working tree that moves the spell still loads the committed policy. The commit that
// approves the move is then judged rather than refused.
func (s *approvedSpellSuite) TestAMovedSpellStillLoadsTheApprovedPolicy() {
	s.Require().NoError(os.RemoveAll(filepath.Join(s.repo.Root(), "a")))
	s.repo.WriteTree(map[string]string{
		"b/x/spell.buzz": `export fun mgs_getName() > str { return "approvedguardspell"; }` + "\n",
		"magusfile.buzz": importingRules("b/x"),
	})

	deps, rules := guard.NewDependencies(s.T().Context(), guard.Wiring{Root: s.repo.Root()})
	s.Require().NoError(deps.LoadFailure)
	s.Require().NotNil(rules)
	rule, err := deps.ApprovedCommandRule(s.T().Context())

	s.Require().NoError(err)
	s.NotNil(rule)
}

// The edit gives the spell an embedded spell's name, which the working tree refuses. The
// approved side reads the committed spell and loads.
func (s *approvedSpellSuite) TestAnUncommittedSpellEditDoesNotReachTheApprovedPolicy() {
	s.repo.Write("a/x/spell.buzz", `export fun mgs_getName() > str { return "go"; }`+"\n")

	deps, _ := guard.NewDependencies(s.T().Context(), guard.Wiring{Root: s.repo.Root()})
	s.Require().ErrorContains(deps.LoadFailure, "magus/spell/go")
	rule, err := deps.ApprovedCommandRule(s.T().Context())

	s.Require().NoError(err)
	s.NotNil(rule)
}

// A spell edit the working tree loads is a pending policy source, so the committed side is
// evaluated beside it rather than taken to match.
func (s *approvedSpellSuite) TestALoadableSpellEditStillEvaluatesTheApprovedPolicy() {
	s.repo.Write("a/x/spell.buzz", `export fun mgs_getName() > str { return "approvededitedguardspell"; }`+"\n")

	deps, rules := guard.NewDependencies(s.T().Context(), guard.Wiring{Root: s.repo.Root()})
	s.Require().NoError(deps.LoadFailure)
	s.Require().NotNil(rules)
	rule, err := deps.ApprovedCommandRule(s.T().Context())

	s.Require().NoError(err)
	s.NotNil(rule, "the edited spell was not counted as a source the load read")
}

const (
	policyGroups = 10
	groupLeaves  = 4
)

// modularPolicy is a root magusfile importing 50 modules in groups. A group names its
// leaves from the workspace root, so the search of its own directory misses.
func modularPolicy() map[string]string {
	files := map[string]string{"magus.yaml": "{}\n"}
	var root strings.Builder
	root.WriteString("import \"magus\";\n")
	for g := range policyGroups {
		fmt.Fprintf(&root, "import \"./policy/group%d\" as group%d;\n", g, g)
		var group strings.Builder
		for l := range groupLeaves {
			fmt.Fprintf(&group, "import \"./policy/leaf%d_%d\" as leaf%d;\n", g, l, l)
			files[fmt.Sprintf("policy/leaf%d_%d.buzz", g, l)] = fmt.Sprintf("export fun leaf() > int { return %d; }\n", l)
		}
		fmt.Fprintf(&group, "export fun group() > int { return leaf0\\leaf() + %d; }\n", g)
		files[fmt.Sprintf("policy/group%d.buzz", g)] = group.String()
	}
	root.WriteString(strings.TrimPrefix(shellAndCommandRules, "import \"magus\";\n"))
	files["magusfile.buzz"] = root.String()
	return files
}

// countGit puts a git on PATH that logs each call. calls returns those since it was last
// called, and restore puts the plain PATH back.
func countGit(tb testing.TB) (calls func() []string, restore func()) {
	tb.Helper()
	if runtime.GOOS == "windows" {
		tb.Skip("the git shim is a shell script")
	}
	git, err := exec.LookPath("git")
	require.NoError(tb, err)
	shim := tb.TempDir()
	log := filepath.Join(shim, "calls")
	script := fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %q\nexec %q \"$@\"\n", log, git)
	require.NoError(tb, os.WriteFile(filepath.Join(shim, "git"), []byte(script), 0o755))
	plain := os.Getenv("PATH")
	tb.Setenv("PATH", fmt.Sprintf("%s%c%s", shim, os.PathListSeparator, plain))
	calls = func() []string {
		logged, err := os.ReadFile(log)
		if !os.IsNotExist(err) {
			require.NoError(tb, err)
		}
		require.NoError(tb, os.WriteFile(log, nil, 0o644))
		return slices.Collect(strings.Lines(string(logged)))
	}
	return calls, func() { tb.Setenv("PATH", plain) }
}

func listings(calls []string) int {
	n := 0
	for _, call := range calls {
		if slices.Contains(strings.Fields(call), "ls-tree") {
			n++
		}
	}
	return n
}

// Most of an import's candidate paths do not exist, so a process per miss grows with the
// policy. The approved load asks for one listing however many modules it imports.
func TestAnApprovedLoadListsTheRevisionOnce(t *testing.T) {
	testkit.Isolate(t)
	repo := testkit.NewRepository(t, modularPolicy())
	repo.Write("policy/leaf0_0.buzz", "export fun leaf() > int { return 100; }\n")
	calls, _ := countGit(t)

	for _, store := range []string{"cold", "warm"} {
		calls()
		deps, _ := guard.NewDependencies(t.Context(), guard.Wiring{Root: repo.Root()})
		require.NoError(t, deps.LoadFailure)
		rule, err := deps.ApprovedCommandRule(t.Context())
		require.NoError(t, err)
		require.NotNil(t, rule)

		got := calls()
		t.Logf("%s bytecode store: %d git processes, %d of them ls-tree", store, len(got), listings(got))
		assert.Equal(t, 1, listings(got), "%s bytecode store", store)
	}
}

func BenchmarkApprovedPolicy(b *testing.B) {
	testkit.Isolate(b)
	repo := testkit.NewRepository(b, modularPolicy())
	repo.Write("policy/leaf0_0.buzz", "export fun leaf() > int { return 100; }\n")
	load := func() guard.Dependencies {
		deps, _ := guard.NewDependencies(b.Context(), guard.Wiring{Root: repo.Root()})
		require.NoError(b, deps.LoadFailure)
		return deps
	}
	approve := func(deps guard.Dependencies) {
		_, err := deps.ApprovedCommandRule(b.Context())
		require.NoError(b, err)
	}
	approve(load())
	calls, restore := countGit(b)
	deps := load()
	calls()
	approve(deps)
	processes := len(calls())
	restore()

	b.Run("working", func(b *testing.B) {
		for b.Loop() {
			_, err := guard.LoadWorkspaceRules(b.Context(), repo.Root(), types.VCSOptions{})
			require.NoError(b, err)
		}
	})
	b.Run("approved", func(b *testing.B) {
		for b.Loop() {
			b.StopTimer()
			deps := load()
			b.StartTimer()
			approve(deps)
		}
		b.ReportMetric(float64(processes), "git/op")
	})
}

func TestHostJudgedMarksOnlyItsContext(t *testing.T) {
	assert.False(t, guard.HostJudged(t.Context()))
	assert.True(t, guard.HostJudged(guard.WithHostJudged(t.Context())))
}
