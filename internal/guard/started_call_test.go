package guard

import (
	"context"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/types"
)

// BuzzSpawnSuite pins buzz-spawn: a command an agent's Buzz program starts meets the typed
// line's whole judgment. The workspace command rule stands in for the rules the line
// rules alone never asked.
type BuzzSpawnSuite struct {
	suite.Suite
	cacheDir string
	root     string
	asked    []string
	deps     Dependencies
}

func TestBuzzSpawnSuite(t *testing.T) { suite.Run(t, new(BuzzSpawnSuite)) }

func (s *BuzzSpawnSuite) SetupTest() {
	ctx, cacheDir := spawnFixture(s.T())
	s.cacheDir = cacheDir
	s.root = hookLocation(ctx, Dependencies{}).workspace
	s.asked = nil
	s.deps = Dependencies{CommandRule: func(_ context.Context, req types.CommandRequest, _ hint.Gate) (verdict.Verdict, error) {
		s.asked = append(s.asked, req.Command)
		if req.Command == "echo forbidden" {
			return verdict.Verdict{Decision: verdict.Deny, Reason: "that word is not allowed here"}, nil
		}
		return verdict.Verdict{Decision: verdict.Defer}, nil
	}}
}

func (s *BuzzSpawnSuite) judge(line string) verdict.Judgment {
	return Judge(withSecrets(WithLocation(s.T().Context(), s.cacheDir, s.root, s.root)), s.deps, Request{Input: line, Session: "buzz-spawn", Host: "claude-code", Dir: s.root})
}

// spawnsForbidden starts the refused command through an aliased import, which only a
// parse of the program reads.
const spawnsForbidden = `magus buzz -e 'import "proc" as p; p\exec("echo", args: ["forbidden"]);'`

func (s *BuzzSpawnSuite) TestTheCommandTypedIsRefused() {
	s.Equal(verdict.Deny, s.judge("echo forbidden").Decision)
}

func (s *BuzzSpawnSuite) TestTheCommandSpawnedAdvisesByDefault() {
	v := s.judge(spawnsForbidden)
	s.Equal(verdict.Advise, v.Decision, v.Reason)
	s.Contains(v.Context, "that word is not allowed here")
	s.Contains(s.asked, "echo forbidden", "the spawned line reached the workspace rule as its own command")
}

func (s *BuzzSpawnSuite) TestAWorkspaceSettingDenyRefusesTheSpawn() {
	s.deps.Builtins = map[string]builtin.Setting{string(denyRuleBuzzSpawn): {Decision: builtin.Deny}}
	v := s.judge(spawnsForbidden)
	s.Equal(verdict.Judgment{Decision: verdict.Deny, Rule: string(denyRuleBuzzSpawn)}, judgedAs(v), v.Context)
	s.Contains(v.Reason, `proc\exec`)
}

func (s *BuzzSpawnSuite) TestASpawnedLineIsJudgedOnce() {
	s.judge(spawnsForbidden)
	count := 0
	for _, c := range s.asked {
		if c == "echo forbidden" {
			count++
		}
	}
	s.Equal(1, count)
}
