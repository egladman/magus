package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"
)

type ContainerSuite struct {
	suite.Suite
	user, root string
}

func TestContainerSuite(t *testing.T) { suite.Run(t, new(ContainerSuite)) }

func (s *ContainerSuite) SetupTest() {
	home := s.T().TempDir()
	s.T().Setenv("XDG_CONFIG_HOME", home)
	s.user = filepath.Join(home, "magus")
	s.root = s.T().TempDir()
	s.Require().NoError(os.MkdirAll(s.user, 0o755))
}

func (s *ContainerSuite) write(dir, body string) string {
	p := filepath.Join(dir, Filename)
	s.Require().NoError(os.WriteFile(p, []byte(body), 0o644))
	return p
}

func (s *ContainerSuite) TestWorkspaceMaySetNoContainerAPI() {
	file := s.write(s.root, "user:\n  container:\n    socket: unix:///var/run/docker.sock\n")
	_, err := LoadWithRoot("", s.root)
	s.Require().ErrorContains(err, file+":2 sets user.container")
	s.Require().ErrorContains(err, "$XDG_CONFIG_HOME/magus/magus.yaml")
}

func (s *ContainerSuite) TestTheUserConfigSetsTheContainerAPI() {
	s.write(s.user, "user:\n  container:\n    socket: unix:///var/run/docker.sock\n")
	cfg, err := LoadWithRoot("", s.root)
	s.Require().NoError(err)
	s.Equal("unix:///var/run/docker.sock", cfg.User.Container.Socket)
}
