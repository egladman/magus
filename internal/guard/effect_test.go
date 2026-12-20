package guard

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/commands"
	"github.com/egladman/magus/libs/clikit/command"
)

type EffectSuite struct{ suite.Suite }

func TestEffectSuite(t *testing.T) { suite.Run(t, new(EffectSuite)) }

func (s *EffectSuite) TestEveryReadLeafReads() {
	command.Walk(commands.Root.Spec.Command, func(path string, c command.Command) {
		if len(c.Children) == 0 && c.Effect == command.EffectRead {
			s.True(magusReadOnly(strings.Fields(path)), "magus %s declares EffectRead", path)
		}
	})
}

func (s *EffectSuite) TestTheVerbsTheGuardAdvisesRead() {
	for _, line := range []string{
		"version", "ls", "describe file x.go", "describe module splice", "describe spell go",
		"describe tool x", "describe workspace", "describe mcp-tool x", "query kind=spell", "explain x", "refs x",
		"doctor", "where", "server status", "vcs ls-files", "vcs checkpoint -o name",
		"affected --explain .", "self update --check",
	} {
		s.True(magusReadOnly(strings.Fields(line)), line)
	}
}

func (s *EffectSuite) TestAFlagThatWritesIsNoRead() {
	for _, line := range []string{
		"vcs checkpoint --preserve", "refs x --rename y", "self update --check=false", "affected ci",
	} {
		s.False(magusReadOnly(strings.Fields(line)), line)
	}
	s.True(magusReadOnly(strings.Fields("refs x --rename y --dry-run")))
}

func (s *EffectSuite) TestAnUnknownWordDeclaresNothing() {
	_, ok := magusEffect([]string{"nonsense"})
	s.False(ok)
}
