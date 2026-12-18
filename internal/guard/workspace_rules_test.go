package guard_test //nolint:testpairing // in-package would close a cycle: the root package imports internal/guard

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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

func TestHostJudgedMarksOnlyItsContext(t *testing.T) {
	assert.False(t, guard.HostJudged(t.Context()))
	assert.True(t, guard.HostJudged(guard.WithHostJudged(t.Context())))
}
