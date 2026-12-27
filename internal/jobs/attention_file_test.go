package jobs

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
)

type attentionFileSuite struct {
	suite.Suite
	loc Location
}

func TestAttentionFile(t *testing.T) { suite.Run(t, new(attentionFileSuite)) }

func (s *attentionFileSuite) SetupTest() {
	root, _ := attentionRoot(s.T())
	s.loc = tempLocation(s.T(), root)
}

// raiser is a subagent a hook vouches for, holding a job by its binding.
func raiser() AttentionCaller {
	return AttentionCaller{
		Origin:    job.Origin{User: "eli", EntryPoint: job.EntryPointHook, Harness: "claude-code", Session: "s1", Agent: "a1"},
		Lease:     "fleet/a",
		LeaseFrom: job.LeaseSourceBinding,
	}
}

// raiserOrigin is [raiser] as a request shows it.
func raiserOrigin() types.AttentionOrigin {
	return types.AttentionOrigin{
		User: "eli", Harness: "claude-code", Session: "s1", Agent: "a1",
		Lease: &types.AttentionLease{Job: "fleet/a", Source: "binding"},
	}
}

// emit leaves e waiting and returns its request's id and its nonce.
func (s *attentionFileSuite) emit(e Emission) (id, nonce string) {
	emitted, err := EmitAttention(s.T().Context(), s.loc, e)
	s.Require().NoError(err)
	pending := s.pending()
	s.Require().NotEmpty(pending)
	return emitted.ID, pending[len(pending)-1]
}

// pending is the nonce of each waiting emission.
func (s *attentionFileSuite) pending() []string {
	pending, err := PendingAttention(s.T().Context(), s.loc.Root)
	s.Require().NoError(err)
	var nonces []string
	for _, e := range pending {
		nonces = append(nonces, e.Nonce)
	}
	return nonces
}

func (s *attentionFileSuite) file(nonce string, by AttentionCaller) (sessions.AttentionRequest, error) {
	run := func(context.Context, string) (job.CapturedRun, error) { return job.CapturedRun{}, nil }
	return FileEmitted(s.T().Context(), s.loc, nonce, by, run)
}

// raised files a request as raiser's and returns its id.
func (s *attentionFileSuite) raised() string {
	id, nonce := s.emit(Emission{Raise: &types.AttentionRaise{Summary: "which name?"}})
	_, err := s.file(nonce, raiser())
	s.Require().NoError(err)
	return id
}

func (s *attentionFileSuite) TestFileEmittedFilesARaiseAsItsCaller() {
	id, nonce := s.emit(Emission{Raise: &types.AttentionRaise{Summary: "which name?", Detail: "both are taken"}})

	got, err := s.file(nonce, raiser())

	s.Require().NoError(err)
	s.Equal(sessions.AttentionRequest{
		ID:         id,
		Invocation: got.Invocation,
		OpenedMs:   got.OpenedMs,
		Outcome:    string(types.OutcomeWaiting),
		Severity:   string(types.SeverityWarning),
		Source:     raiseSource,
		Where:      s.loc.Root,
		Lease:      "fleet/a",
		LeaseFrom:  job.LeaseSourceBinding,
		Message:    "which name?",
		Detail:     "both are taken",
		Job:        &types.AttentionJob{ID: "fleet/a"},
		Origin:     raiserOrigin(),
	}, got)
	s.Equal([]string{id}, openRequestIDs(s.T(), s.loc.Root))
	s.Empty(s.pending())
}

func (s *attentionFileSuite) TestFileEmittedFilesOnce() {
	_, nonce := s.emit(Emission{Raise: &types.AttentionRaise{Summary: "which name?"}})
	_, err := s.file(nonce, raiser())
	s.Require().NoError(err)

	_, err = s.file(nonce, raiser())

	s.Require().ErrorIs(err, os.ErrNotExist)
	s.Len(openRequestIDs(s.T(), s.loc.Root), 1)
}

// The file name comes from a tool's output, so it must not reach another file.
func (s *attentionFileSuite) TestFileEmittedRefusesANameThatIsNoNonce() {
	_, err := s.file("../../requests", raiser())

	s.Require().ErrorIs(err, errBadNonce)
}

// Only the hook says who raised a request, so an emission that says it is not believed.
func (s *attentionFileSuite) TestEmissionDropsUnknownOriginKeys() {
	_, nonce := s.emit(Emission{Raise: &types.AttentionRaise{Summary: "which name?"}})
	dir, err := emittedDir(s.loc.Root)
	s.Require().NoError(err)
	path := filepath.Join(dir, nonce+emittedExt)
	raw, err := os.ReadFile(path)
	s.Require().NoError(err)
	var body map[string]any
	s.Require().NoError(json.Unmarshal(raw, &body))
	forged := map[string]any{"session": "forged", "agent": "forged", "lease": map[string]any{"job": "fleet/forged"}}
	body["origin"], body["lease"] = forged, "fleet/forged"
	raise, ok := body["raise"].(map[string]any)
	s.Require().True(ok)
	raise["origin"], raise["job"], raise["time"] = forged, "fleet/forged", 1
	raw, err = json.Marshal(body)
	s.Require().NoError(err)
	s.Require().NoError(os.WriteFile(path, raw, 0o600))

	got, err := s.file(nonce, raiser())

	s.Require().NoError(err)
	s.Equal(raiserOrigin(), got.Origin)
	s.Equal("fleet/a", got.Job.ID)
	s.Greater(got.OpenedMs, int64(1))
}

// withdrawal leaves a withdrawal of id waiting, citing a file that exists.
func (s *attentionFileSuite) withdrawal(id string) (nonce string) {
	s.Require().NoError(os.WriteFile(filepath.Join(s.loc.Root, "answer.md"), []byte("yes"), 0o600))
	_, nonce = s.emit(Emission{Withdraw: id, Why: &types.AttentionReason{Evidence: []string{"answer.md"}, Note: "found it"}})
	return nonce
}

func (s *attentionFileSuite) TestFileEmittedWithdrawsForTheRaiser() {
	id := s.raised()
	moved := raiser()
	moved.Origin.User, moved.Lease = "someone", "fleet/b"

	got, err := s.file(s.withdrawal(id), moved)

	s.Require().NoError(err, "neither the user nor the job is part of who raised it")
	s.Require().NotNil(got.Withdrawal)
	origin := raiserOrigin()
	origin.User, origin.Lease = "someone", &types.AttentionLease{Job: "fleet/b", Source: "binding"}
	s.Equal(types.AttentionWithdrawal{Evidence: []string{"answer.md"}, Note: "found it", Origin: origin, Time: got.Withdrawal.Time}, *got.Withdrawal)
	s.Empty(openRequestIDs(s.T(), s.loc.Root))
	s.Empty(s.pending())
}

// refusesWithdrawal asserts by may not withdraw id, which stays open with the withdrawal
// still waiting.
func (s *attentionFileSuite) refusesWithdrawal(id, nonce string, by AttentionCaller) {
	s.T().Helper()
	_, err := s.file(nonce, by)
	s.Require().ErrorIs(err, errNotRaiser)
	s.Equal([]string{id}, openRequestIDs(s.T(), s.loc.Root))
	s.Equal([]string{nonce}, s.pending())
}

func (s *attentionFileSuite) TestWithdrawRefusesAnyoneButTheRaiser() {
	id := s.raised()
	nonce := s.withdrawal(id)

	harness, session, agent, parent, unnamed := raiser(), raiser(), raiser(), raiser(), raiser()
	harness.Origin.Harness = "codex"
	session.Origin.Session = "s2"
	agent.Origin.Agent = "a2"
	parent.Origin.Agent = ""
	unnamed.Origin.Session = ""

	s.refusesWithdrawal(id, nonce, harness)
	s.refusesWithdrawal(id, nonce, session)
	s.refusesWithdrawal(id, nonce, agent)
	s.refusesWithdrawal(id, nonce, parent)
	s.refusesWithdrawal(id, nonce, unnamed)
}

func (s *attentionFileSuite) TestWithdrawRefusesAnUnverifiedRequest() {
	typed := raiser()
	typed.Origin.EntryPoint = job.EntryPointCLI
	id, nonce := s.emit(Emission{Raise: &types.AttentionRaise{Summary: "which name?"}})
	_, err := s.file(nonce, typed)
	s.Require().NoError(err)

	s.refusesWithdrawal(id, s.withdrawal(id), raiser())
}

// A record written with the older "host" key names no harness, so its raiser is told that
// rather than that somebody else raised it.
func (s *attentionFileSuite) TestWithdrawRefusesARecordNamingNoHarness() {
	id := s.raised()
	dir, err := sessions.Dir(s.loc.Root)
	s.Require().NoError(err)
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	s.Require().NoError(err)
	rewritten := 0
	for _, path := range files {
		body, err := os.ReadFile(path)
		s.Require().NoError(err)
		rewritten += bytes.Count(body, []byte(`"harness":`))
		s.Require().NoError(os.WriteFile(path, bytes.ReplaceAll(body, []byte(`"harness":`), []byte(`"host":`)), 0o600))
	}
	s.Require().Positive(rewritten)
	nonce := s.withdrawal(id)

	_, err = s.file(nonce, raiser())

	s.Require().ErrorIs(err, errNotRaiser)
	s.ErrorContains(err, "names no harness")
	s.Equal([]string{id}, openRequestIDs(s.T(), s.loc.Root))
}
