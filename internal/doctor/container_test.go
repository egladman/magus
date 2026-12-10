package doctor

import (
	"testing"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/types/check"
	"github.com/stretchr/testify/suite"
)

type containerAPISuite struct{ suite.Suite }

func TestContainerAPISuite(t *testing.T) { suite.Run(t, new(containerAPISuite)) }

func (s *containerAPISuite) run(cfg config.Config) check.Check {
	r := &runner{opts: options{cfg: cfg}, root: s.T().TempDir()}
	return r.checkContainerAPI()
}

// DOCKER_HOST names a socket that does not exist. An unset key must not read it.
// The report stays the fixed table whatever the process sees.
func (s *containerAPISuite) TestDoctorContainerOpensNothing() {
	s.T().Setenv("DOCKER_HOST", "unix:///nonexistent/never-read.sock")
	got := s.run(config.Config{})
	s.Equal(check.Advice, got.Status)
	s.Equal("user.container.socket is unset", got.Message)
	want := append([]string{containerTableHeader}, containerSocketTable...)
	s.Equal(append(want, containerSetHint), got.Details)
	for _, d := range got.Details {
		s.NotContains(d, "never-read")
	}
}

func (s *containerAPISuite) TestASetKeyIsReportedAndNotConnectedTo() {
	var cfg config.Config
	cfg.User.Container.Socket = "unix:///nonexistent/engine.sock"
	got := s.run(cfg)
	s.Equal(check.OK, got.Status)
	s.Equal("user.container.socket is unix:///nonexistent/engine.sock (not connected to)", got.Message)
	s.Empty(got.Details)
}
