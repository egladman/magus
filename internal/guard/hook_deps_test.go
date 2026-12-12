package guard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

// CheckoutJudgeDepsSuite judges from a hook whose working directory is a magus
// source checkout, by a binary that is not that checkout's ./magus and was
// built from another contract.
type CheckoutJudgeDepsSuite struct {
	suite.Suite
	root, binary string
}

func TestCheckoutJudgeDepsSuite(t *testing.T) {
	suite.Run(t, new(CheckoutJudgeDepsSuite))
}

func (s *CheckoutJudgeDepsSuite) SetupTest() {
	s.root = s.T().TempDir()
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, "go.mod"), []byte("module github.com/egladman/magus\n\ngo 1.25\n"), 0o644))
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, "magus"), []byte("#!/bin/sh\n"), 0o755))
	lock := filepath.Join(s.root, "internal", "commands", "testdata", "api.lock")
	s.Require().NoError(os.MkdirAll(filepath.Dir(lock), 0o755))
	s.Require().NoError(os.WriteFile(lock, []byte("config another.key\n"), 0o644))
	s.binary = filepath.Join(s.T().TempDir(), "magus")
	s.Require().NoError(os.WriteFile(s.binary, []byte("#!/bin/sh\n"), 0o755))
}

func (s *CheckoutJudgeDepsSuite) TestAnUndelegatedForeignJudgeLoadsNothing() {
	deps := checkoutJudgeDeps(context.Background(), Dependencies{}, s.root, s.binary)
	s.Error(deps.LoadFailure)
}

// EditGraderSuite grades writes to a workspace that did not open.
type EditGraderSuite struct {
	suite.Suite
	root   string
	load   *interp.LoadError
	grader EditGrader
}

func TestEditGraderSuite(t *testing.T) { suite.Run(t, new(EditGraderSuite)) }

func (s *EditGraderSuite) SetupTest() {
	testkit.Isolate(s.T())
	s.root = s.T().TempDir()
	file := filepath.Join(s.root, "policy", "helper.buzz")
	s.load = &interp.LoadError{Files: []string{file}, File: file, Line: 4, Msg: "undefined: missing", Err: errors.New("broken")}
	s.grader = EditGrader{
		Root: s.root, CacheDir: s.T().TempDir(), LoadErr: s.load,
		Dependencies: func(context.Context) (Dependencies, error) { return Dependencies{}, nil },
	}
}

func (s *EditGraderSuite) grade(rel string) error {
	return s.grader.Judge().Grade(s.T().Context(), filepath.Join(canonicalPath(s.root), rel), []byte("a"), []byte("b"))
}

// A record is refused before any rule or workspace is read, and so is the directory that
// holds it. Its neighbors in the cache dir stay ungraded.
func (s *EditGraderSuite) TestAGuardRecordIsRefused() {
	s.grader.Root = canonicalPath(s.root)
	s.grader.CacheDir = filepath.Join(s.grader.Root, "build", "cache")
	judge := s.grader.Judge()
	for _, rel := range []string{
		"build/cache/guard-policy.jsonl", "build/cache/guard-policy.json", "build/cache/guard-settings.jsonl",
		"build/cache/gate-waivers.jsonl", "build/cache/advisories/served-next.jsonl", "build/cache/guard-unfinished",
		"BUILD/Cache/GUARD-policy.jsonl", "build/cache", "build",
	} {
		path := filepath.Join(s.grader.Root, filepath.FromSlash(rel))
		s.True(judge.Covers(s.T().Context(), path), rel)
		s.ErrorContains(judge.Grade(s.T().Context(), path, nil, nil), "[cache-dir-write]", rel)
	}
	for _, rel := range []string{"build/cache/img/base", "build/cache/guard-policy.jsonl.txt", ""} {
		s.False(s.grader.holdsRecord(filepath.Join(s.grader.Root, filepath.FromSlash(rel))), rel)
	}
}

func (s *EditGraderSuite) TestAGuardRecordOutsideTheWorkspaceIsRefused() {
	path := filepath.Join(canonicalPath(s.grader.CacheDir), policyMarkerFile)
	s.True(s.grader.Judge().Covers(s.T().Context(), path))
	s.ErrorContains(s.grader.Judge().Grade(s.T().Context(), path, nil, nil), "[cache-dir-write]")
}

// A committed side that loads with no write rule is refused too, so the rationale names
// the rule that is missing.
func (s *EditGraderSuite) TestARefusedRepairNamesTheWriteRuleItNeeds() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, "magus"), []byte("#!/bin/sh\n"), 0o755))
	asked := rulesAnswer{unloaded: true, loadFailure: s.load}
	ctx := context.WithValue(s.T().Context(), loadRepairKey{}, true)
	s.True(denyUnloaded(ctx, &asked, judgedCall{seam: seamWrite, changes: true, guardSource: true}, location{workspace: s.root}))
	s.Equal(denyRulePolicyUnloaded, asked.rule)
	s.Contains(asked.answer.Reason, "when a committed write rule loads to judge the edit")
}

func (s *EditGraderSuite) TestAFileTheLoadReadsPasses() { s.NoError(s.grade("policy/helper.buzz")) }

func (s *EditGraderSuite) TestAnyOtherFileIsRefused() {
	s.EqualError(s.grade("notes.txt"), "fs write notes.txt: refused: this workspace does not load, so only the files its load reads can be written; fix this first, with splice: policy/helper.buzz:4: undefined: missing")
}

// An untyped failure lists no file, so it opens none.
func (s *EditGraderSuite) TestAFailureThatListsNoFileRefusesEveryFile() {
	s.grader.LoadErr = errors.New("broken")
	s.ErrorContains(s.grade("policy/helper.buzz"), "fix this first, with splice: broken")
}

func (s *EditGraderSuite) TestNoWorkspaceAndNoFailureRefuses() {
	s.grader.LoadErr = nil
	s.ErrorContains(s.grade("policy/helper.buzz"), "its workspace is not open")
}

func (s *EditGraderSuite) TestRulesThatDoNotResolveRefuse() {
	s.grader.Dependencies = func(context.Context) (Dependencies, error) { return Dependencies{}, errors.New("no rules") }
	s.ErrorContains(s.grade("policy/helper.buzz"), "no rules")
}

// A write rule still judges the file that repairs the load.
func (s *EditGraderSuite) TestTheWriteRuleJudgesTheRepair() {
	s.grader.Dependencies = func(context.Context) (Dependencies, error) {
		return Dependencies{ApprovedWriteRule: func(context.Context) (workspace.WriteRule, error) {
			return func(context.Context, types.WriteRequest, hint.Gate) (verdict.Verdict, error) {
				return verdict.Verdict{Decision: verdict.Deny, Reason: "not yours"}, nil
			}, nil
		}}, nil
	}
	s.ErrorContains(s.grade("policy/helper.buzz"), "not yours")
}

func (s *CheckoutJudgeDepsSuite) TestADelegateKeepsItsRules() {
	ctx := context.WithValue(context.Background(), delegatedByKey{}, filepath.Join(s.root, "magus"))
	deps := checkoutJudgeDeps(ctx, Dependencies{}, s.root, s.binary)
	s.NoError(deps.LoadFailure)
}
