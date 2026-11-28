package bindings

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/types"
)

// NeedsRunsEveryMemberSuite pins that one ctx.needs call runs every member it
// names, local and cross-project, and reports each one that failed.
type NeedsRunsEveryMemberSuite struct {
	suite.Suite
	remote  *remoteRecorder
	run     func() context.Context
	targets map[string]vm.Callable
	exports map[string]vm.Value
	ext     *externalHandles
	ran     *ranLog
}

func TestNeedsRunsEveryMemberSuite(t *testing.T) { suite.Run(t, new(NeedsRunsEveryMemberSuite)) }

func (s *NeedsRunsEveryMemberSuite) SetupTest() {
	root := s.T().TempDir()
	caller := &types.Project{Path: "a", Dir: filepath.Join(root, "a"), TargetPolicies: map[string]types.Target{
		"coverage-badge": {Advisory: true, AdvisoryReason: "renders from a hand-refreshed record"},
	}}
	ws := twoProjectWS{root: root, projects: map[string]*types.Project{
		"a": caller,
		"b": {Path: "b", Dir: filepath.Join(root, "b")},
	}}
	s.remote = &remoteRecorder{fail: map[string]bool{"build": true}}
	cd := interp.NewCrossDispatch(cache.NewTargetRuns())
	cd.InlineWith(func(*types.Project) buzz.TargetInterceptor { return s.remote })
	s.run = func() context.Context {
		ctx := types.WithWorkspace(context.Background(), ws)
		ctx = interp.WithSource(ctx, &interp.Source{Dir: caller.Dir})
		return interp.WithCrossDispatch(ctx, cd)
	}

	s.ran = &ranLog{}
	s.targets = map[string]vm.Callable{}
	s.exports = map[string]vm.Value{}
	for name, fails := range map[string]bool{"lint": true, "format": false, "coverage-badge": false} {
		fn := func(context.Context, []vm.Value) (vm.Value, error) {
			s.ran.add(name)
			if fails {
				return vm.Null, targetFailure{}
			}
			return vm.Null, nil
		}
		s.targets[name] = fn
		s.exports[name] = vm.DirectValue(name, fn)
	}
	s.ext = &externalHandles{}
	for _, target := range []string{"build", "test"} {
		h := vm.DirectValue("b."+target, noop)
		s.ext.register(h, externalTarget{Project: "../b", Target: target})
		s.exports["b."+target] = h
	}
}

func (s *NeedsRunsEveryMemberSuite) needs(ctx context.Context, members ...string) error {
	args := make([]vm.Value, len(members))
	for i, m := range members {
		args[i] = s.exports[m]
	}
	_, err := buildBuzzNeeds(s.targets, s.exports, s.ext)(ctx, args)
	return err
}

func (s *NeedsRunsEveryMemberSuite) TestAFailingCrossProjectMemberAndAFailingLocalMemberBothReport() {
	err := s.needs(s.run(), "b.build", "b.test", "lint", "format")
	s.Require().Error(err)
	s.Contains(err.Error(), "b:build broke")
	s.Contains(err.Error(), "lint: boom")
	s.ElementsMatch([]string{"build", "test"}, s.remote.names(), "the member after the failing one still runs")
	s.ElementsMatch([]string{"lint", "format"}, s.ran.names())
}

func (s *NeedsRunsEveryMemberSuite) TestAParkedCallRunsTheCrossProjectMembersInTheRequest() {
	ctx := types.WithDependencyWait(s.run())
	s.Require().Error(s.needs(ctx, "b.build", "lint"), "the body parks")
	s.Empty(s.remote.names(), "nothing runs under the body's deadline")

	did, err := types.DependencyWaitFromContext(ctx).Do(ctx)
	s.Require().True(did)
	s.Require().Error(err)
	s.Contains(err.Error(), "b:build broke")
	s.Contains(err.Error(), "lint: boom")
}

func (s *NeedsRunsEveryMemberSuite) TestAGatingFailureStillRunsTheAdvisoryMember() {
	err := s.needs(s.run(), "lint", "coverage-badge")
	s.Require().Error(err)
	s.Contains(s.ran.names(), "coverage-badge")
	s.NotContains(err.Error(), "coverage-badge", "an advisory member never fails the composite")
}

// remoteRecorder stands in for the remote project's run: it records each target
// and fails those named in fail.
type remoteRecorder struct {
	fail map[string]bool
	ranLog
}

func (r *remoteRecorder) InterceptTarget(_ context.Context, name string, _ func(context.Context) error) error {
	r.add(name)
	if r.fail[name] {
		return fmt.Errorf("b:%s broke", name)
	}
	return nil
}

type ranLog struct {
	mu  sync.Mutex
	ran []string
}

func (l *ranLog) add(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ran = append(l.ran, name)
}

func (l *ranLog) names() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.ran...)
}

// twoProjectWS answers Root and Get for a fixed set of projects; any other
// reader panics on the nil embedded interface.
type twoProjectWS struct {
	types.WorkspaceRepository
	root     string
	projects map[string]*types.Project
}

func (w twoProjectWS) Root() string { return w.root }

func (w twoProjectWS) Get(path string) *types.Project { return w.projects[path] }
