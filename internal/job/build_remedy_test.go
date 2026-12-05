package job

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/config"
)

type BuildRemedySuite struct {
	suite.Suite
	root string
}

func TestBuildRemedySuite(t *testing.T) {
	suite.Run(t, new(BuildRemedySuite))
}

func (s *BuildRemedySuite) SetupTest() {
	s.root = s.T().TempDir()
}

func (s *BuildRemedySuite) TestThisBinaryRunsTheDeclaredScriptOnTheCheckout() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, config.Filename), []byte("checkout:\n  bootstrap: tools/boot.buzz\n"), 0o644))
	exe, err := os.Executable()
	s.Require().NoError(err)
	s.Contains(buildRemedy(s.root), fmt.Sprintf("`%s buzz tools/boot.buzz -- -C %s`", exe, s.root))
}

func (s *BuildRemedySuite) TestNoDeclaredScriptSaysItFellBackToARelease() {
	remedy := buildRemedy(s.root)
	s.Contains(remedy, "declares no checkout.bootstrap script, so this falls back")
	s.Contains(remedy, "`magus self update`")
}

func (s *BuildRemedySuite) TestTheRemedyNamesNoPinOrAdvance() {
	s.Require().NoError(os.WriteFile(filepath.Join(s.root, config.Filename), []byte("checkout:\n  bootstrap: tools/boot.buzz\n"), 0o644))
	for _, remedy := range []string{buildRemedy(s.root), buildRemedy(s.T().TempDir())} {
		s.NotContains(remedy, "job pin")
		s.NotContains(remedy, "job advance")
	}
}
