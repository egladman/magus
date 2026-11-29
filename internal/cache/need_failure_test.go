package cache

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/types"
)

type NeedFailureSuite struct{ suite.Suite }

func TestNeedFailureSuite(t *testing.T) { suite.Run(t, new(NeedFailureSuite)) }

func (s *NeedFailureSuite) TestWrapKeepsTheErrorText() {
	base := errors.New("[MGS4007] .:conventions failed")
	wrapped := WrapNeedFailure(fmt.Errorf("ctx.needs: %w", base), NeedMember{Target: "conventions", Ref: "outaaaaaaaaaaaa"})

	s.Equal("ctx.needs: [MGS4007] .:conventions failed", wrapped.Error(), "hopChain and causeSignature read this text")
	s.Require().ErrorIs(wrapped, base)
	s.Equal([]types.FailedNeed{{Target: "conventions", Ref: "outaaaaaaaaaaaa"}}, needFailures(fmt.Errorf("ctx.needs: %w", wrapped)))
}

func (s *NeedFailureSuite) TestWrapKeepsTheDeepestMember() {
	inner := WrapNeedFailure(errors.New("golangci exited 1"), NeedMember{Target: "lint-go", Ref: "outbbbbbbbbbbbb"})
	outer := WrapNeedFailure(fmt.Errorf("ctx.needs: %w", inner), NeedMember{Target: "lint", Ref: "outcccccccccccc"})

	s.Equal([]types.FailedNeed{{Target: "lint-go", Ref: "outbbbbbbbbbbbb"}}, needFailures(outer))
}

func (s *NeedFailureSuite) TestEveryJoinedMemberIsListed() {
	lint := WrapNeedFailure(errors.New("golangci exited 1"), NeedMember{Target: "lint-go", Ref: "outbbbbbbbbbbbb"})
	build := WrapNeedFailure(errors.New("go build exited 1"), NeedMember{Target: "go-build", Ref: "outcccccccccccc"})
	joined := fmt.Errorf("ctx.needs: %w", errors.Join(lint, errors.New("no ref to name"), build, lint))

	s.Equal([]types.FailedNeed{
		{Target: "lint-go", Ref: "outbbbbbbbbbbbb"},
		{Target: "go-build", Ref: "outcccccccccccc"},
	}, needFailures(joined), "each member once, in the order the call joined them")
}

func (s *NeedFailureSuite) TestWrapLeavesWhatItCannotName() {
	s.Require().NoError(WrapNeedFailure(nil, NeedMember{Target: "lint", Ref: "outaaaaaaaaaaaa"}))

	boom := errors.New("boom")
	s.Same(boom, WrapNeedFailure(boom, NeedMember{Ref: "outaaaaaaaaaaaa"}), "a member with no target names nothing")
	s.Empty(needFailures(boom))
}

func (s *NeedFailureSuite) TestAMemberWithNoOutputIsListedWithoutARef() {
	inline := WrapNeedFailure(errors.New("vet found 1 issue"), NeedMember{Target: "vet"})
	cross := WrapNeedFailure(errors.New("tsc exited 2"), NeedMember{Target: "console:typecheck"})
	step := WrapNeedFailure(errors.New("go build exited 1"), NeedMember{Target: "go-build", Ref: "outcccccccccccc"})

	s.Equal([]types.FailedNeed{
		{Target: "vet"},
		{Target: "console:typecheck"},
		{Target: "go-build", Ref: "outcccccccccccc"},
	}, needFailures(fmt.Errorf("ctx.needs: %w", errors.Join(inline, cross, step))))
}

func (s *NeedFailureSuite) TestADeeperMemberWithNoOutputIsStillTheOneNamed() {
	inline := WrapNeedFailure(errors.New("vet found 1 issue"), NeedMember{Target: "vet"})
	outer := WrapNeedFailure(fmt.Errorf("ctx.needs: %w", inline), NeedMember{Target: "lint", Ref: "outcccccccccccc"})

	s.Equal([]types.FailedNeed{{Target: "vet"}}, needFailures(outer))
}
