package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"
)

type SelectSuite struct{ suite.Suite }

func TestSelect(t *testing.T) {
	suite.Run(t, new(SelectSuite))
}

func (s *SelectSuite) TestEmptySelectsDefault() {
	src, err := Select("")
	s.Require().NoError(err)
	s.Equal(Source{Socket: DefaultSocket, From: "default"}, src)
}

func (s *SelectSuite) TestUnsetIgnoresOtherEnginesSocketsInHome() {
	home := s.T().TempDir()
	for _, socket := range []string{".colima/default/docker.sock", ".orbstack/run/docker.sock", ".docker/run/docker.sock"} {
		path := filepath.Join(home, socket)
		s.Require().NoError(os.MkdirAll(filepath.Dir(path), 0o755))
		s.Require().NoError(os.WriteFile(path, nil, 0o600))
	}
	s.T().Setenv("HOME", home)
	s.T().Setenv("DOCKER_HOST", "")
	s.Require().NoError(os.Unsetenv("DOCKER_HOST"))
	src, err := Select(os.Getenv("DOCKER_HOST"))
	s.Require().NoError(err)
	s.Equal(Source{Socket: DefaultSocket, From: "default"}, src)
}

func (s *SelectSuite) TestUnixSelectsPath() {
	src, err := Select("unix:///run/user/1000/sock")
	s.Require().NoError(err)
	s.Equal(Source{Socket: "/run/user/1000/sock", From: "DOCKER_HOST"}, src)
}

func (s *SelectSuite) TestUnixWithoutPathIsRefused() {
	_, err := Select("unix://")
	s.ErrorContains(err, "names no socket path")
}

func (s *SelectSuite) TestTCPIsRefused() {
	src, err := Select("tcp://127.0.0.1:2375")
	s.ErrorContains(err, "scheme tcp://")
	s.ErrorContains(err, "unix socket only")
	s.Zero(src)
}

func (s *SelectSuite) TestSSHIsRefused() {
	_, err := Select("ssh://builder@remote")
	s.ErrorContains(err, "scheme ssh://")
}

func (s *SelectSuite) TestNpipeIsRefused() {
	_, err := Select("npipe:////./pipe/engine")
	s.ErrorContains(err, "scheme npipe://")
}

func (s *SelectSuite) TestFdIsRefused() {
	_, err := Select("fd://")
	s.ErrorContains(err, "scheme fd://")
}

func (s *SelectSuite) TestUnknownSchemeIsRefused() {
	_, err := Select("http://localhost")
	s.ErrorContains(err, "scheme http://")
}

func (s *SelectSuite) TestNoSchemeIsRefused() {
	_, err := Select("/var/run/sock")
	s.ErrorContains(err, "names no scheme")
}

func (s *SelectSuite) TestOpenNamesTheSocket() {
	_, err := Open(Source{Socket: DefaultSocket, From: "default"})
	s.ErrorContains(err, "not read in this build")
	s.ErrorContains(err, DefaultSocket)
}
