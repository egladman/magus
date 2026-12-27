package jobs

import (
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/codec/json"
)

type JudgeSuite struct {
	suite.Suite
}

func TestJudgeSuite(t *testing.T) { suite.Run(t, new(JudgeSuite)) }

func (s *JudgeSuite) TestALineRoundTripsKeepingAnUnknownMember() {
	line := `{"api_version":"magus.judge/v1alpha1","authority":"abc","binary":"sha256:1","path":"/j/magus","inputs":"sha256:2","recorded":7,"later":true}`
	var j judge
	s.Require().NoError(json.Unmarshal([]byte(line), &j))
	out, err := json.Marshal(j)
	s.Require().NoError(err)
	s.JSONEq(line, string(out))
}

func (s *JudgeSuite) TestALineOfAnotherVersionIsRefused() {
	var j judge
	s.ErrorContains(json.Unmarshal([]byte(`{"api_version":"magus.judge/v9","authority":"abc"}`), &j), "magus.judge/v9")
}
