package bindings

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/workspace"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	"github.com/stretchr/testify/suite"
)

const slotsModule = `import "magus";
export fun policy(m: magus\SlotMeasures) > magus\SlotClaim {
    return magus\SlotClaim{ floor = 2, ceiling = m.cores };
}`

// slotWS answers Root, Get and All for one root project, all the registry's Apply reads.
type slotWS struct {
	types.WorkspaceRepository
	root string
	proj *types.Project
}

func (w slotWS) Root() string { return w.root }

func (w slotWS) All() []*types.Project { return []*types.Project{w.proj} }

func (w slotWS) Get(path string) *types.Project {
	if path == w.proj.Path {
		return w.proj
	}
	return nil
}

type SlotPolicyBindingSuite struct {
	suite.Suite
	w    *testkit.Workspace
	root string
}

func TestSlotPolicyBindingSuite(t *testing.T) {
	suite.Run(t, new(SlotPolicyBindingSuite))
}

func (s *SlotPolicyBindingSuite) SetupTest() {
	s.w = testkit.NewWorkspace(s.T())
	s.root = s.w.Root()
	s.w.Write("slots.buzz", slotsModule)
}

// load runs src as the magusfile of project path in parse mode, and returns the root
// project with the registered options applied.
func (s *SlotPolicyBindingSuite) load(path, src string) (*types.Project, error) {
	t := s.T()
	file := filepath.Join(s.root, "magusfile.buzz")
	s.w.Write("magusfile.buzz", src)
	reg := workspace.NewWorkspaceRegistry()
	t.Cleanup(func() { _ = reg.Close() })
	ctx := workspace.ContextWithRegistry(t.Context(), reg)
	ctx = interp.WithSource(ctx, &interp.Source{Dir: s.root, Files: []string{file}})
	ctx = interp.WithProjectPath(ctx, path)
	sess := buzz.NewSession(ctx, buzz.WithEmbedded(), buzz.WithSearchPaths(filepath.Join(s.root, "?.buzz")))
	s.Require().NoError(registerAllBuzz(ctx, sess, map[string]vm.Callable{}, map[string]vm.Value{}, true))
	err := sess.Exec(ctx, src)
	_ = sess.Close()
	if err != nil {
		return nil, err
	}
	p := &types.Project{Path: "."}
	s.Require().NoError(reg.Apply(slotWS{root: s.root, proj: p}))
	return p, nil
}

func (s *SlotPolicyBindingSuite) claim(policy types.SlotPolicy) types.SlotClaim {
	s.Require().NotNil(policy)
	claim, err := policy(context.Background(), types.SlotMeasures{Cores: 6})
	s.Require().NoError(err)
	return claim
}

func (s *SlotPolicyBindingSuite) TestTheRootMagusfileDeclaresTheWorkspacePolicy() {
	p, err := s.load(".", `import "magus";
import "./slots" as slots;
magus\slotPolicy(slots\policy);`)
	s.Require().NoError(err)
	s.Equal(types.SlotClaim{Floor: 2, Ceiling: 6}, s.claim(p.WorkspaceSlotPolicy))
	s.Nil(p.SlotPolicy, "the workspace policy is not the project's own")
}

func (s *SlotPolicyBindingSuite) TestAProjectOptionSetsTheProjectsPolicy() {
	p, err := s.load(".", `import "magus";
import "./slots" as slots;
magus\project({ "slotPolicy": slots\policy });`)
	s.Require().NoError(err)
	s.Equal(types.SlotClaim{Floor: 2, Ceiling: 6}, s.claim(p.SlotPolicy))
}

func (s *SlotPolicyBindingSuite) TestAPolicyTheMagusfileDefinesIsRefused() {
	_, err := s.load(".", `import "magus";
fun policy(m: magus\SlotMeasures) > magus\SlotClaim {
    return magus\SlotClaim{ floor = 1, ceiling = 1 };
}
magus\slotPolicy(policy);`)
	s.Require().ErrorIs(err, types.SlotPolicyImportsHostModule)
}

func (s *SlotPolicyBindingSuite) TestASecondDeclarationIsRefused() {
	_, err := s.load(".", `import "magus";
import "./slots" as slots;
magus\slotPolicy(slots\policy);
magus\slotPolicy(slots\policy);`)
	s.Require().Error(err)
	s.Contains(err.Error(), "already declared")
}

func (s *SlotPolicyBindingSuite) TestANestedMagusfileIsRefused() {
	_, err := s.load("web", `import "magus";
import "./slots" as slots;
magus\slotPolicy(slots\policy);`)
	s.Require().Error(err)
	s.Contains(err.Error(), "declare it in the root magusfile")
}
