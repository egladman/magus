package job

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/safetyscissors/access"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
)

type AuthorizeSuite struct {
	suite.Suite
}

func TestAuthorizeSuite(t *testing.T) { suite.Run(t, new(AuthorizeSuite)) }

func (s *AuthorizeSuite) worker() Job {
	return Job{ID: "w", State: StateRunning, Paths: Paths{Write: []string{"internal/x", "a.go"}, Deny: []string{"secret"}}}
}

func (s *AuthorizeSuite) TestAnUnboundActorWritesAnything() {
	prev := s.worker()
	next := prev
	next.Paths.Write = append(next.Paths.Write, "b.go")

	s.NoError(AuthorizeRow(Actor{}, "w", AsDeclaration, prev, next, true, []Job{prev}, specChecks{}))
}

func (s *AuthorizeSuite) TestABoundWorkerShrinksButNeverWidensItsWritePaths() {
	prev := s.worker()
	shrunk, widened := prev, prev
	shrunk.Paths.Write = []string{"a.go"}
	widened.Paths.Write = []string{"internal/x", "a.go", "b.go"}

	s.Require().NoError(AuthorizeRow(Actor{Lease: "w"}, "w", AsDeclaration, prev, shrunk, true, []Job{prev}, specChecks{}))
	var refused *RefusedError
	s.Require().ErrorAs(AuthorizeRow(Actor{Lease: "w"}, "w", AsDeclaration, prev, widened, true, []Job{prev}, specChecks{}), &refused)
	s.Contains(refused.Verdict.Reason, "SHRINK")
	s.Equal("ask your orchestrator to make this write", refused.Verdict.Hint)
}

func (s *AuthorizeSuite) TestABoundWorkerEndsItsRowButNeverPassesIt() {
	prev := s.worker()
	failed, passed := prev, prev
	failed.State, passed.State = StateFail, StatePass

	s.Require().NoError(AuthorizeRow(Actor{Lease: "w"}, "w", AsDeclaration, prev, failed, true, []Job{prev}, specChecks{}))
	s.Error(AuthorizeRow(Actor{Lease: "w"}, "w", AsDeclaration, prev, passed, true, []Job{prev}, specChecks{}))
}

func (s *AuthorizeSuite) TestAChildStaysInsideItsParentsBoundary() {
	parent := s.worker()
	inside := Job{ID: "c", Parent: "w", Paths: Paths{Write: []string{"internal/x/y.go"}, Deny: []string{"secret"}}}
	wider := Job{ID: "c", Parent: "w", Paths: Paths{Write: []string{"elsewhere.go"}, Deny: []string{"secret"}}}
	dropsDeny := Job{ID: "c", Parent: "w", Paths: Paths{Write: []string{"a.go"}}}
	actor, rows := Actor{Lease: "w"}, []Job{parent}

	s.Require().NoError(AuthorizeRow(actor, "c", AsDeclaration, Job{}, inside, false, rows, specChecks{}))
	s.Error(AuthorizeRow(actor, "c", AsDeclaration, Job{}, wider, false, rows, specChecks{}))
	s.Error(AuthorizeRow(actor, "c", AsDeclaration, Job{}, dropsDeny, false, rows, specChecks{}))
}

func (s *AuthorizeSuite) TestAVerdictPassesOnlyARowBelowTheHolder() {
	parent, child := s.worker(), Job{ID: "c", Parent: "w", State: StateExited}
	passed := child
	passed.State = StatePass
	rows := []Job{parent, child}

	s.Require().NoError(AuthorizeRow(Actor{Lease: "w"}, "c", AsVerdict, child, passed, true, rows, specChecks{}))
	s.Error(AuthorizeRow(Actor{Lease: "c"}, "c", AsVerdict, child, passed, true, rows, specChecks{}), "a holder never grades its own row")
}

func (s *AuthorizeSuite) TestAnUnstampedCallerWritesNoRow() {
	prev := s.worker()

	var refused *RefusedError
	s.Require().ErrorAs(AuthorizeRow(Actor{Unstamped: true}, "w", AsDeclaration, prev, prev, true, []Job{prev}, specChecks{}), &refused)
	s.Equal(unstampedRemedy, refused.Verdict.Hint)
}

func (s *AuthorizeSuite) TestAClaimIsRefusedWithNoClaimRule() {
	prev := s.worker()

	s.Error(AuthorizeRow(Actor{}, "w", AsClaim, prev, prev, true, []Job{prev}, specChecks{}), "a claim graded by nothing is refused")
}

func (s *AuthorizeSuite) TestAnAdvanceIsNotAuthorizeRowsToGrade() {
	row := s.worker()

	s.Error(AuthorizeRow(Actor{}, "w", AsAdvance, row, row, true, []Job{row}, specChecks{}), "only the store's Authorizer grades an advance")
}

// authorizeFunc is an [Authorizer] built from one function.
type authorizeFunc func(context.Context, access.Request[Actor, Job, []Job]) (verdict.Verdict, error)

func (f authorizeFunc) Authorize(ctx context.Context, r access.Request[Actor, Job, []Job]) (verdict.Verdict, error) {
	return f(ctx, r)
}

type AdvanceSuite struct {
	suite.Suite
}

func TestAdvanceSuite(t *testing.T) { suite.Run(t, new(AdvanceSuite)) }

// advance declares row a, then advances its authority to "next" through a store opened
// with opts.
func (s *AdvanceSuite) advance(opts ...Option) (Job, error) {
	st, err := Open(s.T().Context(), Config{Dir: s.T().TempDir()}, append(writable(), opts...)...)
	s.Require().NoError(err)
	_, err = st.Update(s.T().Context(), "a", func(*Job) {})
	s.Require().NoError(err)
	return st.Mutate(s.T().Context(), "a", AsAdvance, func(cur *Job, _ bool, _ int64) error {
		cur.Authority = "next"
		return nil
	})
}

func (s *AdvanceSuite) TestAStoreWithNoAuthorizerRefusesAnAdvance() {
	_, err := s.advance()
	var refused *RefusedError
	s.Require().ErrorAs(err, &refused)
	s.Equal(verdict.Deny, refused.Verdict.Decision)
	s.Equal("open the store with WithAuthorizer", refused.Verdict.Hint)
}

func (s *AdvanceSuite) TestTheAuthorizerIsAskedTheAdvance() {
	var asked access.Request[Actor, Job, []Job]
	row, err := s.advance(WithAuthorizer(authorizeFunc(func(_ context.Context, r access.Request[Actor, Job, []Job]) (verdict.Verdict, error) {
		asked = r
		return verdict.Verdict{}, nil
	})))
	s.Require().NoError(err)
	s.Equal("next", row.Authority)
	s.Equal(ActAdvance, asked.Act)
	s.Equal("a", asked.Target.ID)
	s.Len(asked.Detail, 1)
}

func (s *AdvanceSuite) TestADenyRefusesTheAdvanceWithItsHint() {
	deny := verdict.Verdict{Decision: verdict.Deny, Reason: "not yours to advance", Hint: "ask whoever lands it"}
	_, err := s.advance(WithAuthorizer(authorizeFunc(func(context.Context, access.Request[Actor, Job, []Job]) (verdict.Verdict, error) {
		return deny, nil
	})))
	var refused *RefusedError
	s.Require().ErrorAs(err, &refused)
	s.Equal(deny, refused.Verdict)
	s.Contains(err.Error(), "not yours to advance, ask whoever lands it")
}

// The store is the host for an advance. A defer, the zero verdict included, and an advise
// grant it; an ask refuses it as a deny does.
func (s *AdvanceSuite) TestTheAuthorizersDecisionGradesTheAdvance() {
	answer := func(v verdict.Verdict) error {
		_, err := s.advance(WithAuthorizer(authorizeFunc(func(context.Context, access.Request[Actor, Job, []Job]) (verdict.Verdict, error) {
			return v, nil
		})))
		return err
	}
	s.NoError(answer(verdict.Verdict{}))
	s.NoError(answer(verdict.Verdict{Decision: verdict.Defer}))
	s.NoError(answer(verdict.Verdict{Decision: verdict.Advise, Reason: "noted"}))
	var refused *RefusedError
	s.Require().ErrorAs(answer(verdict.Verdict{Decision: verdict.Ask, Reason: "a person approves this"}), &refused)
	s.Equal(verdict.Ask, refused.Verdict.Decision)
}

// A decision the verdict package does not declare is refused naming it, never read as a
// grant.
func (s *AdvanceSuite) TestAnUndeclaredDecisionRefusesTheAdvance() {
	_, err := s.advance(WithAuthorizer(authorizeFunc(func(context.Context, access.Request[Actor, Job, []Job]) (verdict.Verdict, error) {
		return verdict.Verdict{Decision: "allow"}, nil
	})))
	var refused *RefusedError
	s.Require().ErrorAs(err, &refused)
	s.Equal(verdict.Deny, refused.Verdict.Decision)
	s.Contains(refused.Verdict.Reason, `"allow"`)
	s.Contains(refused.Verdict.Hint, "make the Authorizer answer one of")
}

func (s *AdvanceSuite) TestAnAuthorizerErrorFailsTheAdvance() {
	broken := errors.New("rules unreadable")
	_, err := s.advance(WithAuthorizer(authorizeFunc(func(context.Context, access.Request[Actor, Job, []Job]) (verdict.Verdict, error) {
		return verdict.Verdict{}, broken
	})))
	s.ErrorIs(err, broken)
}

func (s *AuthorizeSuite) TestChangedFieldsNamesTheDeclaredFieldsInWireSpelling() {
	prev := s.worker()
	next := prev
	next.Paths.Read, next.MaxAttempts = []string{"docs"}, 2

	changed, err := ChangedFields(prev, next, specChecks{})
	s.Require().NoError(err)
	s.Equal([]string{"paths.read", "max_attempts"}, changed)
}

func (s *AuthorizeSuite) TestChangedFieldsNamesARemoveList() {
	prev := s.worker()
	next := prev
	next.Paths.Remove = []string{"libs/old"}

	changed, err := ChangedFields(prev, next, specChecks{})
	s.Require().NoError(err)
	s.Equal([]string{"paths.remove"}, changed)
}

// A worker that could rewrite its own postcondition's check could grade itself done, so a change
// the caller's CheckSpec sees is a change to the postconditions.
func (s *AuthorizeSuite) TestAWorkerMayNotRewriteItsOwnPostconditionsCheck() {
	prev := s.worker()
	prev.Postconditions = []Postcondition{{ID: "t", Kind: PostconditionKindCheck, Expect: ExpectPassed, Check: checkJSON("test", "."), Accept: []Basis{BasisWitnessed}}}
	respelled, rewritten := prev.Clone(), prev.Clone()
	respelled.Postconditions[0].Check = rawCheck(`{"target":"test"}`)
	rewritten.Postconditions[0].Check = checkJSON("test", ".", "-run", "Nothing")

	s.Require().NoError(AuthorizeRow(Actor{Lease: "w"}, "w", AsDeclaration, prev, respelled, true, []Job{prev}, specChecks{}))
	var refused *RefusedError
	s.Require().ErrorAs(AuthorizeRow(Actor{Lease: "w"}, "w", AsDeclaration, prev, rewritten, true, []Job{prev}, specChecks{}), &refused)
	s.Contains(refused.Verdict.Reason, "postconditions")
}

// A worker that could widen its own postcondition's accept list could grade itself on a weaker
// basis, and one that could rewrite a signature could hold its symbol to any shape.
func (s *AuthorizeSuite) TestAWorkerMayNotRewriteItsOwnPostconditionsAcceptOrSignature() {
	prev := s.worker()
	prev.Postconditions = []Postcondition{
		{ID: "t", Kind: PostconditionKindCheck, Expect: ExpectPassed, Check: checkJSON("test", "."), Accept: []Basis{BasisWitnessed}},
		{ID: "sig", Kind: PostconditionKindSymbol, Expect: ExpectSignature, Symbols: []string{"pkg.F"}, Signature: "func F()"},
	}
	widened, reshaped := prev.Clone(), prev.Clone()
	widened.Postconditions[0].Accept = []Basis{BasisWitnessed, BasisReported}
	reshaped.Postconditions[1].Signature = "func F(int)"

	for name, next := range map[string]Job{"accept": widened, "signature": reshaped} {
		var refused *RefusedError
		s.Require().ErrorAs(AuthorizeRow(Actor{Lease: "w"}, "w", AsDeclaration, prev, next, true, []Job{prev}, specChecks{}), &refused, name)
		s.Contains(refused.Verdict.Reason, "postconditions", name)
	}
	changed, err := ChangedFields(prev, widened, specChecks{})
	s.Require().NoError(err)
	s.Equal([]string{"postconditions"}, changed)
}

func (s *AuthorizeSuite) TestSubsetNarrowsAGlobButNeverWidensIt() {
	s.True(Subset([]string{"internal/job/store.go"}, []string{"internal/**"}))
	s.False(Subset([]string{"internal/**"}, []string{"internal/job/*.go"}))
}

func (s *AuthorizeSuite) TestReadBoundaryIsTheWritePathsWithTheReadPaths() {
	s.Equal([]string{"docs", "a.go"}, ReadBoundary(Job{Paths: Paths{Write: []string{"a.go"}, Read: []string{"docs"}}}))
}
