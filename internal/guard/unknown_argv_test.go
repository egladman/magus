package guard

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/commands"
	"github.com/egladman/magus/libs/clikit/command"
)

type UnknownMagusArgvSuite struct {
	suite.Suite
}

func TestUnknownMagusArgv(t *testing.T) {
	suite.Run(t, new(UnknownMagusArgvSuite))
}

func (s *UnknownMagusArgvSuite) judge(command string) ShellVerdict {
	deps := strict(testDependencies())
	deps.Binary, deps.BinaryVersion = "./magus", "v9.9.9"
	return Evaluate(s.T().Context(), deps, command)
}

func (s *UnknownMagusArgvSuite) refused(command string) ShellVerdict {
	v := s.judge(command)
	s.Equal(denyRuleUnknownMagusArgv, v.Rule.Name, command)
	s.NotEmpty(v.Deny, command)
	return v
}

func (s *UnknownMagusArgvSuite) passes(command string) {
	s.NotEqual(denyRuleUnknownMagusArgv, s.judge(command).Rule.Name, command)
}

func (s *UnknownMagusArgvSuite) TestUnknownTopLevelWordNamesTheNearestCommandAndTheBinary() {
	v := s.refused("./magus affcted ci")
	s.Contains(v.Deny, "`affcted`")
	s.Contains(v.Deny, "`magus affected`")
	s.Contains(v.Deny, "./magus (v9.9.9)")
}

func (s *UnknownMagusArgvSuite) TestUnknownNestedWordNamesTheNearestSibling() {
	v := s.refused("magus graph biuld")
	s.Contains(v.Deny, "`graph biuld`")
	s.Contains(v.Deny, "`magus graph build`")
}

func (s *UnknownMagusArgvSuite) TestUnknownWordUnderANestedClosedGroupNamesTheNearestSibling() {
	v := s.refused("magus agent harness instal")
	s.Contains(v.Deny, "`agent harness instal`")
	s.Contains(v.Deny, "`magus agent harness install`")
}

func (s *UnknownMagusArgvSuite) TestEveryWordMagusServerDispatchesPasses() {
	s.passes("magus server help")
	s.passes("magus server rotate-logs")
	s.passes("magus server --foreground")
}

func (s *UnknownMagusArgvSuite) TestHelpUnderAgentHarnessPasses() {
	s.passes("magus agent harness help")
}

func (s *UnknownMagusArgvSuite) TestListWordUnderAGroupNamesTheLsNounNeverAWrite() {
	v := s.refused("./magus job ls")
	s.Contains(v.Deny, "`job ls`")
	s.Contains(v.Deny, "`magus ls jobs`")
	s.NotContains(v.Deny, "job rm")
}

func (s *UnknownMagusArgvSuite) TestUnbornCommandWithNothingNearNamesNone() {
	v := s.refused("magus zzzzzzzzzz")
	s.NotContains(v.Deny, "nearest")
}

func (s *UnknownMagusArgvSuite) TestUnboundFlagNamesTheLeaf() {
	v := s.refused("./magus run go-test . --budget-waitt 0")
	s.Contains(v.Deny, "`--budget-waitt`")
	s.Contains(v.Deny, "`magus run`")
}

func (s *UnknownMagusArgvSuite) TestUnboundFlagOnANestedLeaf() {
	v := s.refused("magus graph build --bogus")
	s.Contains(v.Deny, "`magus graph build`")
}

func (s *UnknownMagusArgvSuite) TestUnboundShortFlag() {
	s.refused("magus run -Z test .")
}

func (s *UnknownMagusArgvSuite) TestUnknownWordIsRefusedBehindGlobalFlags() {
	s.refused("magus --root . -o json bogus")
}

func (s *UnknownMagusArgvSuite) TestKnownCallsPass() {
	for _, command := range []string{
		"./magus run go-test . --budget-wait 0 -- ./internal/guard",
		"magus run test . --no-cache",
		"magus affected ci --plan",
		"magus -s -vv run test .",
		"magus query kind=spell go",
		"magus query output out1a2b3c --identity",
		"magus ls targets libs/foo",
		"magus describe job x",
		"magus buzz -C . -e 'x'",
		"magus help",
		"magus",
		"magus run test . -- -run TestX --count=1",
		"magus run -h",
		"magus --help",
		"magus run test . --timeout -1",
	} {
		s.passes(command)
	}
}

func (s *UnknownMagusArgvSuite) TestWordsPastTheDoubleDashAreNotRead() {
	s.passes("magus run go-test . -- bogus --bogus")
}

func (s *UnknownMagusArgvSuite) TestUnacceptedArgvTakesAKnownCall() {
	cause, ok := unacceptedArgv([]string{"run", "test", ".", "--timeout", "5m"})
	s.True(ok, cause)
	s.Empty(cause)
}

func (s *UnknownMagusArgvSuite) TestUnacceptedArgvNamesAnUnknownVerbAndTheNearest() {
	cause, ok := unacceptedArgv([]string{"affcted", "ci"})
	s.False(ok)
	s.Equal("no command `affcted`; the nearest is `magus affected`", cause)
}

func (s *UnknownMagusArgvSuite) TestUnacceptedArgvNamesAnUnknownFlagAndItsCommand() {
	cause, ok := unacceptedArgv([]string{"run", "test", ".", "--setup"})
	s.False(ok)
	s.Equal("no flag `--setup` on `magus run`", cause)
}

func (s *UnknownMagusArgvSuite) TestUnacceptedArgvRefusesADurationThatDoesNotParse() {
	cause, ok := unacceptedArgv([]string{"run", "test", ".", "--timeout", "soon"})
	s.False(ok)
	s.Equal("flag `--timeout` does not take 'soon'", cause)
}

func (s *UnknownMagusArgvSuite) TestUnacceptedArgvRefusesAnIntThatDoesNotParse() {
	cause, ok := unacceptedArgv([]string{"run", "test", ".", "--depth=deep"})
	s.False(ok)
	s.Equal("flag `--depth` does not take 'deep'", cause)
}

func (s *UnknownMagusArgvSuite) TestUnacceptedArgvRefusesABoolValueThatIsNotABool() {
	cause, ok := unacceptedArgv([]string{"self", "update", "--check=required"})
	s.False(ok)
	s.Equal("flag `--check` does not take 'required'", cause)
}

func (s *UnknownMagusArgvSuite) TestUnacceptedArgvRefusesAValueFlagWithNoValue() {
	cause, ok := unacceptedArgv([]string{"run", "test", ".", "--timeout"})
	s.False(ok)
	s.Equal("flag `--timeout` needs a value", cause)
}

func (s *UnknownMagusArgvSuite) TestUnacceptedArgvTakesABareNumberOnADurationWithAUnit() {
	_, ok := unacceptedArgv([]string{"run", "test", ".", "--timeout", "5"})
	s.True(ok)
}

func (s *UnknownMagusArgvSuite) TestUnacceptedArgvDoesNotReadPastTheDoubleDash() {
	_, ok := unacceptedArgv([]string{"run", "go-test", ".", "--", "--timeout", "soon"})
	s.True(ok)
}

func (s *UnknownMagusArgvSuite) TestUnacceptedArgvChecksAGlobalFlagTheTreeDeclares() {
	cause, ok := unacceptedArgv([]string{"run", "test", ".", "--concurrency", "many"})
	s.False(ok)
	s.Equal("flag `--concurrency` does not take 'many'", cause)
}

func (s *UnknownMagusArgvSuite) TestSilentShortFlagAfterTheTargetPasses() {
	s.passes("magus run go-test . -s")
}

func (s *UnknownMagusArgvSuite) TestTeeAndJSONLinesOutputPass() {
	s.passes("magus run lint . --tee f -o jsonl")
}

func (s *UnknownMagusArgvSuite) TestNameOutputOnAListPasses() {
	s.passes("magus ls jobs -o name")
	s.passes("magus ls jobs --all -o name")
	s.passes("magus ls job --all -o name")
}

func (s *UnknownMagusArgvSuite) TestJSONOutputOnAQueryPasses() {
	s.passes(`magus query "kind=x" -o json`)
}

func (s *UnknownMagusArgvSuite) TestTimeoutBeforeTheDoubleDashPasses() {
	s.passes("magus job exec x --timeout 20m -- cmd")
}

func (s *UnknownMagusArgvSuite) TestTemplateOutputPasses() {
	s.passes("magus describe job x -o template={{.ID}}")
}

func (s *UnknownMagusArgvSuite) TestBudgetWaitBeforeTheDoubleDashPasses() {
	s.passes("magus run go-test . --budget-wait 0 -- ./internal/guard")
}

func (s *UnknownMagusArgvSuite) TestOtherProgramsAreNotJudged() {
	s.passes("git bogus --bogus")
}

func (s *UnknownMagusArgvSuite) TestEveryDeclaredCommandAndFlagIsBound() {
	command.Walk(commands.Root.Spec.Command, func(path string, c command.Command) {
		if len(c.Children) > 0 {
			return
		}
		argv := strings.Fields(path)
		if flag := firstFlag(c); flag != "" {
			argv = append(argv, "--"+flag)
		}
		v := walkArgv(argv)
		s.Equal(argvAccepted, v.outcome, "%s: %+v", path, v.refusal)
	})
}

func firstFlag(c command.Command) string {
	if len(c.Flags) == 0 {
		return ""
	}
	return c.Flags[0].Name
}
