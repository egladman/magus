package guard

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/ward"
)

type UnjudgedHookSuite struct {
	suite.Suite
	cause error
}

func TestUnjudgedHookSuite(t *testing.T) { suite.Run(t, new(UnjudgedHookSuite)) }

func (s *UnjudgedHookSuite) SetupTest() { s.cause = errors.New("config: magus.yaml: unknown key") }

func (s *UnjudgedHookSuite) write(root, name, content string) {
	s.Require().NoError(os.WriteFile(filepath.Join(root, name), []byte(content), 0o644))
}

func (s *UnjudgedHookSuite) sourceRoot(hook string) string {
	root := s.T().TempDir()
	s.write(root, "go.mod", fmt.Sprintf("module %s\n", ownModule))
	if hook != "" {
		s.write(root, "magus.yaml", fmt.Sprintf("checkout:\n  bootstrap: %s\n", hook))
	}
	return root
}

func (s *UnjudgedHookSuite) answer(root, event string) (Unjudged, string) {
	return UnjudgedHook(root, strings.NewReader(event), s.cause)
}

func unjudgedEvent(command string) string {
	return fmt.Sprintf(`{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":%q}}`, command)
}

func (s *UnjudgedHookSuite) TestAConsumerRepairsByInstallingARelease() {
	root := s.T().TempDir()
	s.write(root, "magus.yaml", "required_version: \"0.4.3\"\n")

	s.Equal([]string{"magus self update --version v0.4.3"}, repairLines(root))
	answer, reason := s.answer(root, unjudgedEvent("magus self update --version v0.4.3"))
	s.Equal(unjudgedRepair, answer)
	s.Empty(reason)
	s.Equal(0, answer.ExitCode())
}

func (s *UnjudgedHookSuite) TestAWorkspaceWithNoRootGetsTheReleaseToo() {
	s.Equal([]string{"magus self update"}, repairLines(""))
}

func (s *UnjudgedHookSuite) TestACheckoutOfMagusRepairsFromSource() {
	lines := repairLines(s.sourceRoot("hack/dev/bootstrap-checkout.buzz"))
	s.Contains(lines, ward.BootstrapCommand)
	s.Contains(lines, "./magus buzz hack/dev/bootstrap-checkout.buzz")
	s.NotContains(lines, ward.RelinkAt(""), "no ./magus to relink")
	s.NotContains(lines, "magus self update")
}

// Over a ./magus the guard refuses every go build and the fallback, so only the
// checkout.bootstrap hook is printed, both spellings of it.
func (s *UnjudgedHookSuite) TestACheckoutHoldingABinaryRepairsThroughItsHook() {
	const hook = "hack/dev/bootstrap-checkout.buzz"
	root := s.sourceRoot(hook)
	s.write(root, "magus", "")

	s.Equal([]string{jobs.CheckoutBootstrap(hook, root), "./magus buzz " + hook}, repairLines(root))
}

func (s *UnjudgedHookSuite) TestACheckoutHoldingABinaryWithNoHookInstallsARelease() {
	root := s.sourceRoot("")
	s.write(root, "magus", "")

	s.Equal([]string{"magus self update"}, repairLines(root))
}

// requireRepairLinesPass judges every repair line of a checkout declaring a hook and a
// fallback, holding a ./magus when withBinary, as the loaded guard would.
func (s *UnjudgedHookSuite) requireRepairLinesPass(withBinary bool) {
	root := s.sourceRoot("")
	s.write(root, "magus.yaml", "checkout:\n  bootstrap: hack/dev/bootstrap-checkout.buzz\n  fallback:\n    - GOEXPERIMENT=jsonv2 go -C {checkout} run -trimpath ./cmd/magus run go-build --no-cache .\n")
	if withBinary {
		s.write(root, "magus", "")
	}
	ctx := WithLocation(s.T().Context(), s.T().TempDir(), root, "")
	for _, line := range repairLines(root) {
		s.Empty(judgeOwnBuild(ctx, root, line).Deny, line)
	}
}

func (s *UnjudgedHookSuite) TestEveryRepairLinePassesTheGuardWithNoBinary() {
	s.requireRepairLinesPass(false)
}

func (s *UnjudgedHookSuite) TestEveryRepairLinePassesTheGuardOverABinary() {
	s.requireRepairLinesPass(true)
}

// A key this binary predates loads no policy, yet the declared fallback still repairs.
func (s *UnjudgedHookSuite) TestADeclaredFallbackRepairsPastAnUnknownKey() {
	root := s.T().TempDir()
	s.write(root, "magus.yaml", "newer_key: 1\ncheckout:\n  fallback:\n    - go -C {checkout} build ./...\n")
	line := fmt.Sprintf("go -C %s build ./...", root)
	s.Equal([]string{"magus self update", line}, repairLines(root))
	answer, reason := s.answer(root, unjudgedEvent(line))
	s.Equal(unjudgedRepair, answer)
	s.Empty(reason)
}

func (s *UnjudgedHookSuite) TestAnOrdinaryCallIsRefusedNamingCauseAndRepair() {
	answer, reason := s.answer(s.sourceRoot(""), unjudgedEvent("touch x"))
	s.Equal(unjudgedRefused, answer)
	s.Equal(2, answer.ExitCode())
	s.Contains(reason, "magus guard could not judge this call, so it is refused: config: magus.yaml: unknown key")
	s.Contains(reason, fmt.Sprintf("`%s`", ward.BootstrapCommand))
}

func (s *UnjudgedHookSuite) TestTheRepairChainedToAnythingIsRefused() {
	answer, _ := s.answer(s.sourceRoot(""), unjudgedEvent(ward.BootstrapCommand+" && rm -rf x"))
	s.Equal(unjudgedRefused, answer)
}

func (s *UnjudgedHookSuite) TestAReadIsRefused() {
	answer, _ := s.answer("", `{"hook_event_name":"PreToolUse","tool_name":"Read","tool_input":{"file_path":"magus self update"}}`)
	s.Equal(unjudgedRefused, answer)
}

func (s *UnjudgedHookSuite) TestABareLineIsJudgedAsTheCommand() {
	answer, _ := s.answer("", "  magus self update\n")
	s.Equal(unjudgedRepair, answer)
}

func (s *UnjudgedHookSuite) TestAnEmptyEventIsRefused() {
	answer, _ := s.answer("", "")
	s.Equal(unjudgedRefused, answer)
}

func (s *UnjudgedHookSuite) TestAnEventNeverClosedReadsAsEmpty() {
	r, w := io.Pipe()
	defer w.Close()
	s.Empty(readHookEvent(r, 10*time.Millisecond))
}

func (s *UnjudgedHookSuite) TestAStopEndsAndSaysWhy() {
	answer, reason := s.answer("", `{"hook_event_name":"Stop","stop_hook_active":false}`)
	s.Equal(unjudgedStop, answer)
	s.Equal(1, answer.ExitCode())
	s.Contains(reason, "magus guard could not judge this stop, so it ends unjudged")
	s.Contains(reason, "`magus self update`")
}

func (s *UnjudgedHookSuite) TestAFailedGlueRefusesItsHostsCall() {
	answer, reason, isHook := FailedGlue("", strings.NewReader(unjudgedEvent("touch x")), false, s.cause)
	s.True(isHook)
	s.Equal(2, answer.ExitCode())
	s.Contains(reason, "its hook glue stopped before it answered: config: magus.yaml: unknown key")
	s.Contains(reason, "agent harness install")
}

func (s *UnjudgedHookSuite) TestAFailedGlueNamedByItsHostIsAHookWhateverItWasHanded() {
	answer, _, isHook := FailedGlue("", strings.NewReader("touch x"), true, s.cause)
	s.True(isHook)
	s.Equal(unjudgedRefused, answer)
}

func (s *UnjudgedHookSuite) TestAFailedScriptNoHostCalledKeepsItsOwnFailure() {
	_, reason, isHook := FailedGlue("", strings.NewReader("some lines"), false, s.cause)
	s.False(isHook)
	s.Empty(reason)
}
