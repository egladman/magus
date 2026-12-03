package guard

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/safetyscissors/job"
)

type SetAsideSuite struct {
	suite.Suite
	dir string
}

func TestSetAsideSuite(t *testing.T) {
	suite.Run(t, new(SetAsideSuite))
}

func (s *SetAsideSuite) SetupTest() {
	s.dir = s.T().TempDir()
}

func (s *SetAsideSuite) record(members string) string {
	return fmt.Sprintf(`{"api_version":%q,"id":"a",%s}`, job.APIVersion, members)
}

func (s *SetAsideSuite) fires(command string) string {
	return agentSetAsideFires(command, s.dir, DialectBash)
}

func (s *SetAsideSuite) heredoc(members string) string {
	return fmt.Sprintf("magus job apply --stdin <<'EOF'\n%s\nEOF", s.record(members))
}

func (s *SetAsideSuite) TestAHeredocSettingWorkAsideIsDenied() {
	line := s.heredoc(`"left_unmerged":"scrapped"`)
	s.Equal(denyAgentSetAside, s.fires(line))
	s.Contains(s.fires(line), "magus job apply --stdin")
}

func (s *SetAsideSuite) TestAnEchoPipedSetAsideIsDenied() {
	s.Equal(denyAgentSetAside, s.fires(fmt.Sprintf("echo '%s' | ./magus job apply --stdin", s.record(`"left_unmerged":"scrapped"`))))
}

func (s *SetAsideSuite) TestAFileSettingWorkAsideIsDenied() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.dir, "rec.json"), []byte(s.record(`"left_unmerged":"scrapped"`)), 0o600))
	s.Equal(denyAgentSetAside, s.fires("magus job apply -f rec.json"))
	s.Equal(denyAgentSetAside, s.fires("magus job apply --stdin < rec.json"))
	s.Equal(denyAgentSetAside, s.fires("cat rec.json | magus job apply --stdin"))
}

func (s *SetAsideSuite) TestAnInvalidRecordNamingTheFieldIsStillDenied() {
	s.Equal(denyAgentSetAside, s.fires(`magus job apply --stdin <<< '{"left_unmerged":"x"}'`))
}

func (s *SetAsideSuite) TestARecordThatSetsNothingAsidePasses() {
	s.Empty(s.fires(s.heredoc(`"done":true`)))
	s.Empty(s.fires(`magus job apply --stdin <<< 'not json'`))
}

func (s *SetAsideSuite) TestAReadOnlyApplyPasses() {
	s.Empty(s.fires("magus job apply --dry-run --stdin < \"$f\""))
	s.Empty(s.fires("magus job apply --help"))
	s.Empty(s.fires("magus job apply --schema"))
}

func (s *SetAsideSuite) TestARecordTheGuardCannotReadIsDenied() {
	s.Equal(denyAgentSetAsideUnread, s.fires(`magus job apply --stdin < "$f"`))
	s.Equal(denyAgentSetAsideUnread, s.fires(`echo "$rec" | magus job apply --stdin`))
	s.Equal(denyAgentSetAsideUnread, s.fires(`magus job apply -f "$f"`))
	s.Equal(denyAgentSetAsideUnread, s.fires("magus job apply -f missing.json"))
	s.Equal(denyAgentSetAsideUnread, s.fires("magus job apply --stdin"))
	s.Equal(denyAgentSetAsideUnread, s.fires("magus job apply --stdin <<'EOF'"))
}

func (s *SetAsideSuite) TestOtherCommandsPass() {
	s.Empty(s.fires("magus job ls"))
	s.Empty(s.fires(`echo "$x" | magus job fork --stdin`))
	s.Empty(s.fires("grep left_unmerged rec.json"))
}

func (s *SetAsideSuite) TestTheRuleJudgesEveryLine() {
	line := s.heredoc(`"left_unmerged":"scrapped"`)
	v := Evaluate(s.T().Context(), strict(testDependencies()), line)
	s.Equal(denyRule{Name: denyRuleAgentSetAside}, v.Rule)
	s.NotEmpty(v.Deny)
}
