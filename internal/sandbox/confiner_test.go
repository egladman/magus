package sandbox

import (
	"context"
	"errors"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	"github.com/egladman/magus/types"
)

// wrapper is a fake Confiner that prefixes the command with its name, the way a
// wrapping tool would, and logs what it does.
type wrapper struct {
	name string
	// err makes it unsupported; partial makes it confine partially, lacking partial.
	err     error
	partial string
	inner   Confiner
	log     *[]string
	rules   *Rules
}

func (w wrapper) Supported(ctx context.Context) (bool, error) {
	if w.inner != nil {
		if ok, err := w.inner.Supported(ctx); !ok || err != nil {
			return ok, err
		}
	}
	if w.partial != "" {
		return true, &PartialError{Missing: w.partial}
	}
	return w.err == nil, w.err
}

// answering is a Confiner that answers Supported as told and never confines.
type answering struct {
	ok  bool
	err error
}

func (a answering) Supported(context.Context) (bool, error) { return a.ok, a.err }

func (answering) Confine(*exec.Cmd, Rules) (func(), error) {
	return nil, errors.New("answering never confines")
}

func (w wrapper) Confine(cmd *exec.Cmd, rules Rules) (func(), error) {
	innerRelease := func() {}
	if w.inner != nil {
		r, err := w.inner.Confine(cmd, rules)
		if err != nil {
			return nil, err
		}
		innerRelease = r
	}
	if w.rules != nil {
		*w.rules = rules
	}
	cmd.Path = "/wrap/" + w.name
	cmd.Args = append([]string{w.name}, cmd.Args...)
	*w.log = append(*w.log, "confine "+w.name)
	return func() {
		*w.log = append(*w.log, "release "+w.name)
		innerRelease()
	}, nil
}

// The Policy owns the mode; a Confiner only answers whether it can and rewrites cmd.
type ConfinerSuite struct {
	suite.Suite
	log []string
}

func TestConfinerSuite(t *testing.T) { suite.Run(t, new(ConfinerSuite)) }

func (s *ConfinerSuite) SetupTest() { s.log = nil }

func (s *ConfinerSuite) policy(mode types.SandboxMode, c Confiner) *Policy {
	return BuildPolicy(PolicyOptions{Mode: mode, Workspace: s.T().TempDir()}, WithConfiner(c))
}

func (s *ConfinerSuite) TestConfineRewritesTheCommandAndReleaseFreesIt() {
	p := s.policy(types.SandboxModeRequired, wrapper{name: "box", log: &s.log})
	cmd := exec.Command("/bin/true")
	release, err := p.Confine(s.T().Context(), cmd)
	s.Require().NoError(err)
	s.Equal([]string{"box", "/bin/true"}, cmd.Args)
	s.Equal("/wrap/box", cmd.Path)
	release()
	s.Equal([]string{"confine box", "release box"}, s.log)
}

// A provider stacks by confining the same Cmd after the kernel it wraps.
func (s *ConfinerSuite) TestAProviderStacksOnTheConfinerItWraps() {
	kernel := wrapper{name: "kernel", log: &s.log}
	p := s.policy(types.SandboxModeRequired, wrapper{name: "provider", inner: kernel, log: &s.log})
	cmd := exec.Command("/bin/true")
	release, err := p.Confine(s.T().Context(), cmd)
	s.Require().NoError(err)
	s.Equal([]string{"provider", "kernel", "/bin/true"}, cmd.Args, "the provider runs the kernel's command")
	release()
	s.Equal([]string{"confine kernel", "confine provider", "release provider", "release kernel"}, s.log)
}

func (s *ConfinerSuite) TestAProviderIsUnavailableWhereTheKernelIs() {
	kernel := wrapper{name: "kernel", err: errors.New("no kernel sandbox"), log: &s.log}
	p := s.policy(types.SandboxModeRequired, wrapper{name: "provider", inner: kernel, log: &s.log})
	_, err := p.KernelConfines()
	s.ErrorContains(err, "no kernel sandbox")
}

func (s *ConfinerSuite) TestRequiredRefusesWhereTheConfinerCannot() {
	p := s.policy(types.SandboxModeRequired, wrapper{name: "box", err: errors.New("no box here"), log: &s.log})
	ok, err := p.KernelConfines()
	s.False(ok)
	s.Require().ErrorIs(err, types.SandboxRequired)
	s.ErrorContains(err, p.Workspace)
	s.ErrorContains(err, "no box here", "the refusal says why")

	cmd := exec.Command("/bin/true")
	release, err := p.Confine(s.T().Context(), cmd)
	s.Require().ErrorIs(err, types.SandboxRequired)
	s.NotNil(release)
	s.Equal([]string{"/bin/true"}, cmd.Args)
	s.Empty(s.log, "nothing was confined")
}

func (s *ConfinerSuite) TestBestEffortRunsUnconfinedWhereTheConfinerCannot() {
	p := s.policy(types.SandboxModeBestEffort, wrapper{name: "box", err: errors.New("no box here"), log: &s.log})
	ok, err := p.KernelConfines()
	s.Require().NoError(err)
	s.False(ok)

	cmd := exec.Command("/bin/true")
	release, err := p.Confine(s.T().Context(), cmd)
	s.Require().NoError(err)
	release()
	s.Equal([]string{"/bin/true"}, cmd.Args, "the child runs as it was")
	s.Empty(s.log)
}

func (s *ConfinerSuite) TestRequiredRefusesPartialConfinement() {
	p := s.policy(types.SandboxModeRequired, wrapper{name: "box", partial: "no truncation", log: &s.log})
	ok, err := p.KernelConfines()
	s.False(ok)
	s.Require().ErrorIs(err, types.SandboxRequired)
	s.ErrorContains(err, "no truncation", "the refusal names what is missing")

	_, err = p.Confine(s.T().Context(), exec.Command("/bin/true"))
	s.Require().ErrorIs(err, types.SandboxRequired)
	s.Empty(s.log, "nothing was confined")
}

func (s *ConfinerSuite) TestBestEffortTakesPartialConfinement() {
	p := s.policy(types.SandboxModeBestEffort, wrapper{name: "box", partial: "no truncation", log: &s.log})
	ok, err := p.KernelConfines()
	s.Require().NoError(err)
	s.True(ok)

	cmd := exec.Command("/bin/true")
	release, err := p.Confine(s.T().Context(), cmd)
	s.Require().NoError(err)
	release()
	s.Equal([]string{"box", "/bin/true"}, cmd.Args, "the child runs confined")
}

// An answer outside the Supported contract confines nothing, and says why.
func (s *ConfinerSuite) refusesAnswer(answer answering, why string) {
	ok, err := s.policy(types.SandboxModeBestEffort, answer).KernelConfines()
	s.Require().NoError(err)
	s.False(ok)

	_, err = s.policy(types.SandboxModeRequired, answer).KernelConfines()
	s.Require().ErrorIs(err, types.SandboxRequired)
	s.ErrorContains(err, why)
}

func (s *ConfinerSuite) TestSupportedWithAnErrorThatIsNotPartialConfinesNothing() {
	s.refusesAnswer(answering{ok: true, err: errors.New("odd")}, "not a *PartialError")
}

func (s *ConfinerSuite) TestUnsupportedWithoutAReasonConfinesNothing() {
	s.refusesAnswer(answering{}, "gave no reason")
}

func (s *ConfinerSuite) TestANilConfinerConfinesNothing() {
	_, err := s.policy(types.SandboxModeRequired, nil).KernelConfines()
	s.Require().ErrorIs(err, types.SandboxRequired)
	s.ErrorContains(err, "nil Confiner")
}

func (s *ConfinerSuite) TestANilPolicyLeavesTheCommandAlone() {
	var p *Policy
	cmd := exec.Command("/bin/true")
	release, err := p.Confine(s.T().Context(), cmd)
	s.Require().NoError(err)
	release()
	s.Equal([]string{"/bin/true"}, cmd.Args)
}

// A Scoped policy confines through the confiner its workspace policy was built with.
func (s *ConfinerSuite) TestAScopedPolicyKeepsItsConfiner() {
	p := s.policy(types.SandboxModeRequired, wrapper{name: "box", log: &s.log})
	cmd := exec.Command("/bin/true")
	_, err := p.Scoped(nil, nil).Confine(s.T().Context(), cmd)
	s.Require().NoError(err)
	s.Equal([]string{"confine box"}, s.log)
}

// A Confiner is handed the resolved grants, the caches and the temp dir among them.
func (s *ConfinerSuite) TestTheConfinerIsHandedThePolicysRules() {
	var got Rules
	ws, cache, tmp := s.T().TempDir(), s.T().TempDir(), s.T().TempDir()
	p := BuildPolicy(PolicyOptions{Mode: types.SandboxModeRequired, Workspace: ws, CacheDir: cache, TempDir: tmp},
		WithConfiner(wrapper{name: "box", log: &s.log, rules: &got}))
	_, err := p.Confine(s.T().Context(), exec.Command("/bin/true"))
	s.Require().NoError(err)
	ws, cache, tmp = filesystem.ResolveRulePath(ws), filesystem.ResolveRulePath(cache), filesystem.ResolveRulePath(tmp)
	s.Contains(got.Write, ws)
	s.Contains(got.Exec, ws)
	s.Contains(got.Read, cache)
	s.Equal([]string{cache}, got.Caches)
	s.Equal(p.TempDir, got.TempDir)
	s.Contains(got.Write, tmp)
}
