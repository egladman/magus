package checkout

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/vcs"
)

type RulesSuite struct {
	suite.Suite
	now   time.Time
	rules Rules
}

func TestRules(t *testing.T) { suite.Run(t, new(RulesSuite)) }

func (s *RulesSuite) SetupTest() {
	s.now = time.Now()
	s.rules = Rules{
		Main: "/repos/magus", Own: "/repos/magus-wt-own", Roots: ownedRoots("/c", nil),
		MadeBy: map[string]string{"/repos/magus-wt-made": "fix/made"}, Now: s.now, KeepRecent: time.Hour,
	}
}

func (s *RulesSuite) at(path string) Observation {
	return Observation{Worktree: Worktree{Path: path, Branch: "agent-x", Head: "abc"}, Touched: s.now.Add(-2 * time.Hour)}
}

// record is the unprotected, unused record of a checkout s.at observed.
func (s *RulesSuite) record(path string, kind Kind, policy Policy) Checkout {
	return Checkout{
		Path: path, Kind: kind, Branch: "agent-x", Head: "abc", MadeBy: s.rules.MadeBy[path],
		UsedBy: []string{}, Phase: PhaseUnused, Policy: policy,
		Protections: []Protection{}, Touched: s.now.Add(-2 * time.Hour).Unix(), KiB: -1,
	}
}

func (s *RulesSuite) TestOwnership() {
	rules := Rules{Roots: ownedRoots("/c", []string{"/extra/", ""})}
	s.True(rules.Managed("/c/magus/tmp/job"))
	s.True(rules.Managed("/c/magus/checkouts/job"))
	s.True(rules.Managed("/extra/a"))
	s.True(rules.Managed("/r/.claude/worktrees/a"))
	s.False(rules.Managed("/c/magus/tmpx/job"))
	s.False(rules.Managed("/extra/../elsewhere"))
	s.False(rules.Managed("/other"))
}

func (s *RulesSuite) TestEachKindFixesItsPolicy() {
	ours := vcs.CheckoutLockReason
	review := s.at("/elsewhere/review")
	review.Lock = &ours
	s.Equal(s.record("/repos/magus", KindPrimary, PolicyKeep), s.rules.Record(s.at("/repos/magus")))
	s.Equal(s.record("/repos/magus-wt-made", KindMagus, PolicyRemove), s.rules.Record(s.at("/repos/magus-wt-made")))
	magus := s.record("/elsewhere/review", KindMagus, PolicyRemove)
	magus.Protections = []Protection{{Key: "locked", Reason: "locked: " + ours}}
	s.Equal(magus, s.rules.Record(review))
	s.Equal(s.record("/c/magus/tmp/spike", KindManaged, PolicyRemove), s.rules.Record(s.at("/c/magus/tmp/spike")))
	s.Equal(s.record("/repos/magus-wt-adopted", KindOther, PolicyKeep), s.rules.Record(s.at("/repos/magus-wt-adopted")))
}

func (s *RulesSuite) TestAUserPutsItInUseAndProtectsIt() {
	s.rules.UsedBy = map[string][]string{"/repos/magus-wt-made": {"fix/login"}}
	want := s.record("/repos/magus-wt-made", KindMagus, PolicyRemove)
	want.Phase, want.UsedBy = PhaseUsed, []string{"fix/login"}
	want.Protections = []Protection{{Key: "used", Reason: "fix/login is working in it"}}
	s.Equal(want, s.rules.Record(s.at("/repos/magus-wt-made")))
}

func (s *RulesSuite) TestProtectionsNameTheirCause() {
	o := s.at("/repos/magus-wt-own")
	o.Dirty, o.Unpublished, o.Touched = 2, 1, s.now.Add(-5*time.Minute)
	s.rules.PIDs = map[string][]string{o.Path: {"42"}}
	theirs := "in use"
	o.Lock = &theirs
	s.Equal([]Protection{
		{Key: "own", Reason: "the caller's own checkout"},
		{Key: "locked", Reason: "locked: in use"},
		{Key: "dirty", Reason: "2 uncommitted files"},
		{Key: "unpublished", Reason: "1 commit on no remote and not in the base"},
		{Key: "process", Reason: "working directory of pid 42"},
		{Key: "recent", Reason: "touched 5m ago, within --keep-recent"},
	}, s.rules.Record(o).Protections)
}

func (s *RulesSuite) TestMagusOwnLockKeepsNothingOnACheckoutAJobMade() {
	ours := vcs.CheckoutLockReason
	made := s.at("/repos/magus-wt-made")
	made.Lock = &ours
	s.Empty(s.rules.Record(made).Protections)
}

func (s *RulesSuite) TestAGoneOrUnbornCheckoutHasNoTouchedTime() {
	gone := s.at("/repos/magus-wt-made")
	gone.Dirty = -1
	want := s.record("/repos/magus-wt-made", KindMagus, PolicyRemove)
	want.Touched = 0
	want.Protections = []Protection{{Key: "gone", Reason: "checkout or Git metadata missing"}}
	s.Equal(want, s.rules.Record(gone))
	unborn := s.at("/repos/magus-wt-made")
	unborn.Head = ""
	want.Head = unborn.Head
	want.Protections = []Protection{{Key: "unborn", Reason: "the checkout has no HEAD commit"}}
	s.Equal(want, s.rules.Record(unborn))
}

func (s *RulesSuite) TestAProcessCountsInItsDeepestCheckout() {
	trees := []Worktree{{Path: "/work/repo"}, {Path: "/work/repo/.claude/worktrees/busy"}, {Path: "/work/repo-sibling"}}
	pids, err := processesByTree("p4242\nfcwd\nn/work/repo/.claude/worktrees/busy/sub\np77\nfcwd\nn/\np9\nn/work/repo-sibling\n", trees)
	s.Require().NoError(err)
	s.Equal(map[string][]string{"/work/repo/.claude/worktrees/busy": {"4242"}, "/work/repo-sibling": {"9"}}, pids)
	_, err = processesByTree("", trees)
	s.ErrorContains(err, "lsof returned no working directories")
}

func (s *RulesSuite) TestAge() {
	s.Equal("5m", Age(5*time.Minute))
	s.Equal("90m", Age(90*time.Minute))
	s.Equal("3h", Age(3*time.Hour))
	s.Equal("3d", Age(72*time.Hour))
}
