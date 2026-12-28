//go:build !wasm

package std

import (
	"context"
	"os"
	"testing"

	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/libs/reagent/object"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
	typesvcs "github.com/egladman/magus/types/vcs"
	"github.com/stretchr/testify/suite"
)

type magusHandleSuite struct{ suite.Suite }

func TestMagusHandle(t *testing.T) { suite.Run(t, new(magusHandleSuite)) }

func (s *magusHandleSuite) TestJobResultDecodesThroughTheVersionedDecoder() {
	result, err := decodeJobResult(map[string]any{
		"api_version":   job.ResultAPIVersion,
		"changed_paths": []any{"internal/job/lifecycle.go"},
		"validation": map[string]any{
			"command":    "magus run test .",
			"output_ref": "out123",
		},
		"unresolved": map[string]any{"risks": []any{}},
	})
	s.Require().NoError(err)
	s.Equal(object.Version(job.ResultAPIVersion), result.Version)
	s.Equal("out123", result.Validation.OutputRef)
}

func (s *magusHandleSuite) TestJobResultRefusesAFieldTheVerifierIgnores() {
	_, err := decodeJobResult(map[string]any{
		"api_version":   job.ResultAPIVersion,
		"changed_paths": []any{},
		"validation":    map[string]any{},
		"unresolved":    map[string]any{"risks": []any{}},
		"claimed_pass":  true,
	})
	s.Require().ErrorContains(err, "claimed_pass")
}

// emitting is a context whose workspace has a session store of its own.
func (s *magusHandleSuite) emitting() (ctx context.Context, root string) {
	testkit.Isolate(s.T())
	root = s.T().TempDir()
	return types.WithWorkspace(s.T().Context(), &ledgerWorkspace{root: root}), root
}

func (s *magusHandleSuite) pending(root string) []jobs.Emission {
	pending, err := jobs.PendingAttention(s.T().Context(), root)
	s.Require().NoError(err)
	return pending
}

// The hook matches an emission to the command it saw, so the arguments and directory have
// to be this process's own.
func (s *magusHandleSuite) TestSessionRaiseEmitsWhatTheProcessRan() {
	ctx, root := s.emitting()
	dir, err := os.Getwd()
	s.Require().NoError(err)
	raise := types.AttentionRaise{Summary: "which name?"}

	emitted, err := MagusSessionRaise(ctx, types.Session{}, raise)

	s.Require().NoError(err)
	s.NotEmpty(emitted.ID)
	pending := s.pending(root)
	s.Require().Len(pending, 1)
	s.Equal(jobs.Emission{Nonce: pending[0].Nonce, Root: root, Dir: dir, Argv: os.Args, Time: pending[0].Time, Raise: &raise}, pending[0])
}

func (s *magusHandleSuite) TestSessionWithdrawEmitsItsReason() {
	ctx, root := s.emitting()
	why := types.AttentionReason{Evidence: []string{"answer.md"}}

	emitted, err := MagusSessionWithdraw(ctx, types.Session{}, "att-0123456789ab", why)

	s.Require().NoError(err)
	s.Equal(types.AttentionEmitted{ID: "att-0123456789ab"}, emitted)
	pending := s.pending(root)
	s.Require().Len(pending, 1)
	dir, err := os.Getwd()
	s.Require().NoError(err)
	s.Equal(jobs.Emission{Nonce: pending[0].Nonce, Root: root, Dir: dir, Argv: os.Args, Time: pending[0].Time, Withdraw: "att-0123456789ab", Why: &why}, pending[0])
}

func (s *magusHandleSuite) TestSessionRaiseUnderADryRunEmitsNothing() {
	ctx, root := s.emitting()

	emitted, err := MagusSessionRaise(types.WithTrace(ctx), types.Session{}, types.AttentionRaise{Summary: "which name?"})

	s.Require().NoError(err)
	s.Empty(emitted.ID)
	s.Empty(s.pending(root))
}

func (s *magusHandleSuite) TestSessionRaiseIsRefusedInAGuardRule() {
	ctx, root := s.emitting()

	_, err := MagusSessionRaise(jobs.WithSnapshot(ctx, jobs.Snapshot{}), types.Session{}, types.AttentionRaise{Summary: "which name?"})

	s.Require().ErrorContains(err, "a guard rule judges a call")
	s.Empty(s.pending(root))
}

func (s *magusHandleSuite) TestSessionRaiseNeedsAWorkspace() {
	_, err := MagusSessionRaise(s.T().Context(), types.Session{}, types.AttentionRaise{Summary: "which name?"})
	s.Require().ErrorContains(err, "MGS1022")
}

func (s *magusHandleSuite) TestMovedPathsNamesEachDigestThatMoved() {
	at := typesvcs.Checkpoint{Revision: "r1"}
	c := types.Change{At: at, Files: map[string]string{"a.go": "1", "b.go": "2"}}

	got := movedPaths(c, at, map[string]string{"a.go": "1", "b.go": "3", "c.go": "4"})

	s.Equal([]string{"b.go", "c.go"}, got)
}

func (s *magusHandleSuite) TestMovedPathsNamesAMovedRevision() {
	c := types.Change{At: typesvcs.Checkpoint{Revision: "r1"}}

	got := movedPaths(c, typesvcs.Checkpoint{Revision: "r2"}, nil)

	s.Equal([]string{"HEAD r1 -> r2"}, got)
}

func (s *magusHandleSuite) TestTierOptionsKeepTheVCSDiffForNoPaths() {
	got := tierOptions(types.Change{Base: "abc123"}, types.TierOptions{Base: "ignored", Paths: []string{}})

	s.Equal(types.TierOptions{Base: "abc123"}, got)
}

func (s *magusHandleSuite) TestTierOptionsKeepNamedPaths() {
	got := tierOptions(types.Change{}, types.TierOptions{Paths: []string{"notes/v1.md"}, Checkout: "/other"})

	s.Equal(types.TierOptions{Paths: []string{"notes/v1.md"}, Checkout: "/other"}, got)
}

func (s *magusHandleSuite) TestMovedPathsIsEmptyForTheSameTree() {
	at := typesvcs.Checkpoint{Revision: "r1", PatchDigest: "p"}
	c := types.Change{At: at, Files: map[string]string{"a.go": "1"}}

	s.Empty(movedPaths(c, at, map[string]string{"a.go": "1"}))
}
