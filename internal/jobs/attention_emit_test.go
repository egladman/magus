package jobs

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/types"
)

// attentionEmitSuite emits into a store of its own. The clock moves one second a reading,
// so emissions are told apart by when they were made. logged is what the display shows.
type attentionEmitSuite struct {
	suite.Suite
	loc    Location
	at     time.Time
	logged bytes.Buffer
}

func TestAttentionEmit(t *testing.T) { suite.Run(t, new(attentionEmitSuite)) }

func (s *attentionEmitSuite) SetupTest() {
	root, _ := attentionRoot(s.T())
	s.loc = tempLocation(s.T(), root)
	s.at = time.UnixMilli(1_000)
	s.loc.Clock = func() time.Time {
		s.at = s.at.Add(time.Second)
		return s.at
	}
	s.showing(slog.LevelInfo)
}

// showing makes the display show records from level up.
func (s *attentionEmitSuite) showing(level slog.Level) {
	s.logged.Reset()
	prev := slog.Default()
	s.T().Cleanup(func() { slog.SetDefault(prev) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&s.logged, &slog.HandlerOptions{Level: level})))
}

func (s *attentionEmitSuite) emission() Emission {
	return Emission{Dir: "/repo/web", Argv: []string{"./magus", "buzz", "ask.buzz"}}
}

func (s *attentionEmitSuite) raise(summary string) Emission {
	e := s.emission()
	e.Raise = &types.AttentionRaise{Summary: summary}
	return e
}

func (s *attentionEmitSuite) emit(e Emission) types.AttentionEmitted {
	emitted, err := EmitAttention(s.T().Context(), s.loc, e)
	s.Require().NoError(err)
	return emitted
}

func (s *attentionEmitSuite) pending() []Emission {
	pending, err := PendingAttention(s.T().Context(), s.loc.Root)
	s.Require().NoError(err)
	return pending
}

func (s *attentionEmitSuite) TestEmitWritesOneFileAndOneMarker() {
	e := s.emission()
	e.Raise = &types.AttentionRaise{
		Summary:  "which name?",
		Detail:   "both are taken elsewhere",
		Options:  []types.AttentionOption{{Label: "first", Means: "keep it", Recommended: true}, {Label: "second"}},
		Evidence: []string{"out7d9854884403"},
	}
	s.emit(e)

	pending := s.pending()
	s.Require().Len(pending, 1)
	want := e
	want.Nonce, want.Root, want.Time = pending[0].Nonce, s.loc.Root, 2_000
	s.Equal(want, pending[0])
	s.Contains(s.logged.String(), fmt.Sprintf(`msg="magus:attention-emitted %s" notice=hint`, want.Nonce))
	s.Equal([]string{want.Nonce}, EmittedIn(s.logged.String()))

	dir, err := emittedDir(s.loc.Root)
	s.Require().NoError(err)
	entries, err := os.ReadDir(dir)
	s.Require().NoError(err)
	s.Require().Len(entries, 1)
	info, err := entries[0].Info()
	s.Require().NoError(err)
	s.Equal(os.FileMode(0o600), info.Mode())
	s.Empty(openRequestIDs(s.T(), s.loc.Root), "emitting opens no request")
}

// The raiser holds the id before the request is filed, so filing must arrive at it.
func (s *attentionEmitSuite) TestEmitReturnsTheIDFilingStores() {
	e := s.raise(" which name? ")
	emitted := s.emit(e)

	filed, err := raiseAttention(s.T().Context(), s.loc, *e.Raise, raiseStart("fleet/a"))

	s.Require().NoError(err)
	s.Equal(types.AttentionEmitted{ID: filed.ID}, emitted)
}

func (s *attentionEmitSuite) TestEmitCarriesAWithdrawal() {
	e := s.emission()
	e.Withdraw, e.Why = "att-0123456789ab", &types.AttentionReason{Job: "fleet/b", Note: "it moved"}

	s.Equal(types.AttentionEmitted{ID: "att-0123456789ab"}, s.emit(e))

	pending := s.pending()
	s.Require().Len(pending, 1)
	e.Nonce, e.Root, e.Time = pending[0].Nonce, s.loc.Root, 2_000
	s.Equal(e, pending[0])
}

func (s *attentionEmitSuite) refuses(e Emission, want error) {
	s.T().Helper()
	_, err := EmitAttention(s.T().Context(), s.loc, e)
	s.Require().ErrorIs(err, want)
	s.Empty(s.pending())
	s.Empty(s.logged.String())
}

func (s *attentionEmitSuite) TestEmitRefusesAnUnanswerableRaise() {
	s.refuses(s.raise("  "), errBadRaise)
}

func (s *attentionEmitSuite) TestEmitRefusesAnEmptyBody() {
	s.refuses(s.emission(), errBadEmission)
}

func (s *attentionEmitSuite) TestEmitRefusesARaiseThatAlsoWithdraws() {
	e := s.raise("which name?")
	e.Withdraw = "att-0123456789ab"
	s.refuses(e, errBadEmission)
}

func (s *attentionEmitSuite) TestEmitRefusesAWithdrawalWithNoReason() {
	e := s.emission()
	e.Withdraw = "att-0123456789ab"
	s.refuses(e, errBadEmission)
}

func (s *attentionEmitSuite) TestEmitRefusesAWithdrawalCitingTwoReasons() {
	e := s.emission()
	e.Withdraw, e.Why = "att-0123456789ab", &types.AttentionReason{Job: "fleet/b", Repeats: "att-ba9876543210"}
	s.refuses(e, errBadEmission)
}

// With no marker no hook can file it, and it must not be lost as well.
func (s *attentionEmitSuite) TestEmitKeepsTheFileWhenTheDisplayHidesTheMarker() {
	s.showing(slog.LevelWarn)

	s.emit(s.raise("which name?"))

	s.Empty(s.logged.String())
	s.Len(s.pending(), 1)
}

func (s *attentionEmitSuite) TestPendingListsUnfiled() {
	s.Empty(s.pending(), "a store with no emission yet")

	s.emit(s.raise("first?"))
	s.emit(s.raise("second?"))

	var summaries []string
	for _, e := range s.pending() {
		summaries = append(summaries, e.Raise.Summary)
	}
	s.Equal([]string{"first?", "second?"}, summaries)
}

func (s *attentionEmitSuite) TestPendingReportsABrokenEmissionBesideTheRest() {
	s.emit(s.raise("first?"))
	dir, err := emittedDir(s.loc.Root)
	s.Require().NoError(err)
	broken := filepath.Join(dir, "broken"+emittedExt)
	s.Require().NoError(os.WriteFile(broken, []byte("{"), 0o600))

	pending, err := PendingAttention(s.T().Context(), s.loc.Root)

	s.Require().ErrorContains(err, broken)
	s.Len(pending, 1)
}

// A hook killed while filing leaves its claim, which must not hide the request.
func (s *attentionEmitSuite) TestPendingReportsAClaimLeftBehind() {
	s.emit(s.raise("first?"))
	dir, err := emittedDir(s.loc.Root)
	s.Require().NoError(err)
	path := filepath.Join(dir, s.pending()[0].Nonce)
	s.Require().NoError(os.Rename(path+emittedExt, path+claimedExt))

	pending, err := PendingAttention(s.T().Context(), s.loc.Root)

	s.Require().ErrorContains(err, path+claimedExt)
	s.Empty(pending)
}

func (s *attentionEmitSuite) TestPendingReportsAnEmissionUnderAnotherName() {
	s.emit(s.raise("first?"))
	dir, err := emittedDir(s.loc.Root)
	s.Require().NoError(err)
	s.Require().NoError(os.Rename(filepath.Join(dir, s.pending()[0].Nonce+emittedExt), filepath.Join(dir, "other"+emittedExt)))

	pending, err := PendingAttention(s.T().Context(), s.loc.Root)

	s.Require().ErrorContains(err, "it names itself")
	s.Empty(pending)
}

// The request store's readers must never meet an emission.
func (s *attentionEmitSuite) TestEmissionsSitApartFromTheRequests() {
	filed, err := raiseAttention(s.T().Context(), s.loc, types.AttentionRaise{Summary: "filed?"}, raiseStart(""))
	s.Require().NoError(err)
	s.emit(s.raise("emitted?"))

	s.Equal([]string{filed.ID}, openRequestIDs(s.T(), s.loc.Root))
}

func (s *attentionEmitSuite) TestEmittedInReadsNestedStrings() {
	a, b := "0123456789abcdef0123456789abcdef", "fedcba9876543210fedcba9876543210"
	response := map[string]any{
		"stdout": "nothing here",
		"stderr": fmt.Sprintf("warn: x\nmagus:attention-emitted %[1]s\nmagus:attention-emitted %[1]s\n", b),
		"parts":  []any{map[string]any{"text": "magus:attention-emitted " + a}, 4.0, nil, true},
	}

	s.Equal([]string{a, b}, EmittedIn(response))
}

func (s *attentionEmitSuite) TestEmittedInIgnoresACutOffMarker() {
	s.Empty(EmittedIn("magus:attention-emitted 0123456789abcdef"))
	s.Empty(EmittedIn(nil))
}
