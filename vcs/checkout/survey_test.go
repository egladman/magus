package checkout

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type SurveySuite struct {
	suite.Suite
	survey Survey
	root   string
	topic  string
	list   string
	usedBy map[string][]string
}

func TestSurvey(t *testing.T) { suite.Run(t, new(SurveySuite)) }

// The fixture is real directories with a scripted git: only reads reach the disk.
func (s *SurveySuite) SetupTest() {
	s.root = s.T().TempDir()
	s.topic = filepath.Join(s.root, ".claude/worktrees/topic")
	s.Require().NoError(os.MkdirAll(filepath.Join(s.root, ".git/admin"), 0o700))
	s.Require().NoError(os.MkdirAll(s.topic, 0o700))
	s.Require().NoError(os.WriteFile(filepath.Join(s.topic, ".git"), []byte("gitdir: ../../../.git/admin\n"), 0o600))
	s.usedBy = nil
	s.list = fmt.Sprintf("worktree %s\nHEAD abc\nbranch refs/heads/main\n\nworktree %s\nHEAD def\nbranch refs/heads/agent-topic\n\n", s.root, s.topic)
	s.survey = Survey{
		Root: s.root, Base: "main",
		Git: func(_ context.Context, args []string, _ string) (string, int, error) {
			switch args[0] {
			case "worktree":
				return strings.ReplaceAll(s.list, "\n", "\x00"), 0, nil
			case "rev-parse":
				return "abc\n", 0, nil
			case "rev-list":
				return "0\n", 0, nil
			case "--no-optional-locks":
				return "", 0, nil
			}
			s.FailNow("unexpected git command", "%v", args)
			return "", 1, nil
		},
		MadeBy:    func(context.Context) (map[string]string, error) { return nil, nil },
		UsedBy:    func(context.Context) (map[string][]string, error) { return s.usedBy, nil },
		Processes: func(context.Context) (string, error) { return "p1\nn/\n", nil },
		Stat:      func(_ context.Context, name string) (os.FileInfo, error) { return os.Lstat(name) },
		ReadFile: func(_ context.Context, name string) (string, error) {
			b, err := os.ReadFile(name)
			return string(b), err
		},
		Usage: func(context.Context, string) (int64, error) { return 2048, nil },
	}
}

func (s *SurveySuite) TestABareMainRepositoryIsNoCheckoutAndFailsNothing() {
	bare := filepath.Join(s.root, "repo.git")
	s.list = fmt.Sprintf("worktree %s\nbare\n\nworktree %s\nHEAD def\nbranch refs/heads/agent-topic\n\n", bare, s.topic)
	s.survey.Root = s.topic
	got, err := s.survey.List(s.T().Context(), ListOptions{})
	s.Require().NoError(err)
	s.Require().Len(got, 1)
	s.Equal(s.topic, got[0].Path)
	s.Equal(KindManaged, got[0].Kind)
	_, err = s.survey.List(s.T().Context(), ListOptions{Paths: []string{bare}})
	s.ErrorContains(err, "no checkout is registered at "+bare)
}

func (s *SurveySuite) TestADetachedCheckoutNamesNoBranch() {
	s.list = strings.Replace(s.list, "branch refs/heads/agent-topic", "detached", 1)
	got, err := s.survey.List(s.T().Context(), ListOptions{Paths: []string{s.topic}})
	s.Require().NoError(err)
	s.Require().Len(got, 1)
	s.Empty(got[0].Branch)
	s.Equal("def", got[0].Head)
}

func (s *SurveySuite) TestACheckoutWithNoCommitReportsNoHead() {
	s.list = strings.Replace(s.list, "HEAD def", "HEAD "+strings.Repeat("0", 40), 1)
	got, err := s.survey.List(s.T().Context(), ListOptions{Paths: []string{s.topic}})
	s.Require().NoError(err)
	s.Require().Len(got, 1)
	s.Empty(got[0].Head)
	s.Equal([]Protection{{Key: "unborn", Reason: "the checkout has no HEAD commit"}}, got[0].Protections)
}

func (s *SurveySuite) TestAMissingDirectoryIsGoneAndNoCommitIsUnborn() {
	empty := s.T().TempDir()
	o, err := s.survey.Observe(s.T().Context(), Worktree{Path: empty, Head: "abc"}, "main")
	s.Require().NoError(err)
	s.Equal(-1, o.Dirty)
	o, err = s.survey.Observe(s.T().Context(), Worktree{Path: empty}, "main")
	s.Require().NoError(err)
	s.True(o.Unborn())
}

func (s *SurveySuite) TestListReadsEveryCheckout() {
	s.usedBy = map[string][]string{s.topic: {"fix/topic"}}
	got, err := s.survey.List(s.T().Context(), ListOptions{})
	s.Require().NoError(err)
	s.Require().Len(got, 2)
	for i := range got {
		s.Positive(got[i].Touched, got[i].Path)
		got[i].Touched = 0
	}
	s.Equal([]Checkout{
		{
			Path: s.root, Kind: KindPrimary, Branch: "main", Head: "abc", UsedBy: []string{},
			Phase: PhaseUnused, Policy: PolicyKeep, KiB: -1,
			Protections: []Protection{{Key: "own", Reason: "the caller's own checkout"}},
		},
		{
			Path: s.topic, Kind: KindManaged, Branch: "agent-topic", Head: "def", UsedBy: []string{"fix/topic"},
			Phase: PhaseUsed, Policy: PolicyRemove, KiB: -1,
			Protections: []Protection{{Key: "used", Reason: "fix/topic is working in it"}},
		},
	}, got)
}

func (s *SurveySuite) TestListSelectsAndMeasures() {
	got, err := s.survey.List(s.T().Context(), ListOptions{Paths: []string{s.topic, s.topic}, Measure: true})
	s.Require().NoError(err)
	s.Require().Len(got, 1)
	got[0].Touched = 0
	s.Equal([]Checkout{{
		Path: s.topic, Kind: KindManaged, Branch: "agent-topic", Head: "def", UsedBy: []string{},
		Phase: PhaseUnused, Policy: PolicyRemove, Protections: []Protection{}, KiB: 2048,
	}}, got)
}

func (s *SurveySuite) TestListRefusesAPathNoCheckoutHolds() {
	_, err := s.survey.List(s.T().Context(), ListOptions{Paths: []string{filepath.Join(s.root, "nowhere")}})
	s.ErrorContains(err, "no checkout is registered at "+filepath.Join(s.root, "nowhere"))
	_, err = s.survey.List(s.T().Context(), ListOptions{Paths: []string{"relative"}})
	s.ErrorContains(err, "not absolute and clean")
}

func (s *SurveySuite) TestASurveyWithoutItsTwoQuestionsIsAnError() {
	s.survey.UsedBy = nil
	_, err := s.survey.Rules(s.T().Context(), []Worktree{{Path: s.root}}, nil, 0)
	s.ErrorContains(err, "needs MadeBy and UsedBy")
}

func (s *SurveySuite) TestKeepRecentMustBeNonnegative() {
	_, err := s.survey.Rules(s.T().Context(), []Worktree{{Path: s.root}}, nil, -1)
	s.ErrorContains(err, "keep-recent must be nonnegative")
}
