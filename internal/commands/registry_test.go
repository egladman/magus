package commands

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/libs/clikit/command"
)

type registrySuite struct{ suite.Suite }

func TestRegistry(t *testing.T) { suite.Run(t, new(registrySuite)) }

// The job command's verb collects a result, so it is reap and nothing is called wait.
func (s *registrySuite) TestJobVerbIsReap() {
	var verbs []string
	command.Walk(Root.Spec.Command, func(path string, c command.Command) {
		if strings.HasPrefix(path, "job ") {
			verbs = append(verbs, strings.TrimPrefix(path, "job "))
		}
	})
	s.Contains(verbs, "reap")
	s.NotContains(verbs, "wait")
}
