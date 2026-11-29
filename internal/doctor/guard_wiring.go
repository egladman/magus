package doctor

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/types/check"
)

// checkGuardWiring asks whether anything in this checkout hands the guard a
// command. A fresh worktree has no host config, so its rules go unenforced
// silently. It probes the binary, then verifies each declared host's config.
func (r *runner) checkGuardWiring(ctx context.Context) check.Check {
	wired, err := workspace.WiredHarnesses(r.ws)
	if err != nil {
		return unknownWiring("guard-wiring", err)
	}
	return checkGuardWiring(ctx, r.ws.Root(), guardProbeBudget, wired...)
}

// guardProbeBudget bounds the probe, which loads the workspace to answer. A hung
// binary must not hang an interactive report. It is a parameter so a test on a
// loaded machine can raise it without loosening what ships.
const guardProbeBudget = 5 * time.Second

// checkGuardWiring is the free-function core. wiredNames are magusfile-selected
// harness spell names, the only source now that JSON descriptors are gone.
func checkGuardWiring(ctx context.Context, root string, budget time.Duration, wiredNames ...string) check.Check {
	const name = "guard-wiring"

	bin, ok := resolveGuardBinaryForWiring(root)
	if !ok {
		return check.Check{
			Name:    name,
			Status:  check.Fail,
			Message: "no ./magus and no magus on PATH, so the guard probe could not run",
			Details: []string{"build one: " + hint.Run.With("build", ".")},
		}
	}

	probeCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, bin, "shell", "-o", "name")
	cmd.Dir = root
	cmd.Stdin = strings.NewReader("git stash")
	stdout, runErr := cmd.Output()
	firstLine := strings.SplitN(strings.TrimSpace(string(stdout)), "\n", 2)[0]
	var exitErr *exec.ExitError
	exitedNonZero := errors.As(runErr, &exitErr) && exitErr.ExitCode() != 0
	if firstLine != "deny" || !exitedNonZero {
		exit := "0"
		switch {
		case exitErr != nil:
			exit = strconv.Itoa(exitErr.ExitCode())
		case runErr != nil:
			exit = runErr.Error()
		}
		return check.Check{
			Name:    name,
			Status:  check.Fail,
			Message: "the guard probe did not return a deny",
			Details: []string{
				fmt.Sprintf("command: printf 'git stash' | %s shell -o name", bin),
				"stdout:  " + firstLine,
				"exit:    " + exit,
				"rebuild: " + hint.Run.With("build", "."),
			},
		}
	}

	ctx = agent.ContextWithWiredHarnesses(ctx, wiredNames)
	ids, err := agent.KnownHarnesses(ctx, wiredNames...)
	if err != nil {
		return check.Check{Name: name, Status: check.Fail, Message: "could not load harness descriptors", Details: []string{err.Error()}}
	}
	var wired, problems, advice []string
	for _, id := range ids {
		verification, err := agent.VerifyHarness(ctx, root, id)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", id, err))
			continue
		}
		// Where the host never ran the plugin check skips, so CI passes.
		// An unknown currency is advice: no command can make it known.
		pluginLine := fmt.Sprintf("%s harness plugin is %s: %s", id, verification.Plugin.Status, verification.Plugin.Reason)
		switch plugin := verification.Plugin; {
		case plugin.Status == agent.HarnessPluginUninstalled, plugin.Status == agent.HarnessPluginDisabled, plugin.Status == agent.HarnessPluginBehind:
			problems = append(problems, pluginLine)
		case plugin.Failing():
			advice = append(advice, pluginLine)
		}
		if verification.Tool.Failing() {
			problems = append(problems, fmt.Sprintf("%s tool rows are %s: %s", id, verification.Tool.Status, verification.Tool.Reason))
		}
		if verification.Status == agent.HarnessSkillsOnly {
			// Wires no guard at all by design; nothing here is a problem to report,
			// and Path == "" already routes it out of `wired` below.
			continue
		}
		if verification.Status != agent.HarnessVerified {
			problems = append(problems, fmt.Sprintf("%s harness is %s: %s", id, verification.Status, verification.Reason))
			continue
		}
		if verification.Path == "" {
			continue
		}
		wired = append(wired, verification.Path)
	}

	if len(problems) > 0 {
		return check.Check{
			Name:    name,
			Status:  check.Fail,
			Message: "harness wiring is incomplete",
			Details: append(append([]string{}, problems...), advice...),
		}
	}
	if len(advice) > 0 {
		msg := fmt.Sprintf("%d plugin verdict(s) unknown", len(advice))
		if len(wired) > 0 {
			msg = fmt.Sprintf("guard verified through %d harness config path(s); %s", len(wired), msg)
		}
		return check.Check{
			Name:    name,
			Status:  check.Advice,
			Message: msg,
			Details: append(append([]string{}, wired...), advice...),
		}
	}
	if len(wired) == 0 {
		return check.Check{
			Name:    name,
			Status:  check.Advice,
			Message: "no harness descriptor found in this checkout; the guard rules exist but no collaborator is configured to invoke them",
			Details: []string{
				"wire magus\\harness.provider(<spell>) in the root magusfile (several hosts are fine)",
			},
		}
	}
	return check.Check{
		Name:    name,
		Status:  check.OK,
		Message: fmt.Sprintf("guard verified through %d harness config path(s)", len(wired)),
		Details: wired,
	}
}

