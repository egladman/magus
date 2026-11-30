package ward

import (
	"slices"
	"strings"

	"github.com/egladman/magus/internal/service/identity"
	"github.com/egladman/magus/spells"
	"github.com/egladman/magus/types"
)

// Check returns the kind-coherence violations for a resolved op (empty when the op
// is coherent). opName is used only to phrase the diagnostic.
//
// The checks are command-specific because a flag can have opposite meanings across tools. A
// service must remain attached for readiness and stop handling, and a command must terminate.
// Correct the operation kind when argv contradicts it.
func Check(opName string, op spells.Op) []*types.DiagnosticError {
	var out []*types.DiagnosticError
	if op.IsService() {
		if flag, ok := detachFlag(op.Command); ok {
			out = append(out, types.DiagnosticErrorf(types.ServiceOpDetached,
				"service op %q detaches with %q: magus forks a service in the foreground and "+
					"supervises it, so detaching breaks stdout capture, readiness, and stop. "+
					"Drop the detach flag, or make this a command op if you really want it detached.",
				opName, flag))
		}
	} else {
		if flag, ok := watchFlag(op.Command); ok {
			out = append(out, types.DiagnosticErrorf(types.CommandOpNeverExits,
				"command op %q runs a watcher with %q: a command op runs to completion, so a "+
					"never-exiting watch process hangs the run. Make this a service op instead.",
				opName, flag))
		}
	}
	return out
}

// detachFlag reports the detach flag present in a container run command, scoped to
// container runtimes so a bare -d in an unrelated tool (dnsmasq -d = foreground) is
// not misread. It recognizes -d, --detach, --detach=true, and combined short-flag
// blocks like -itd.
func detachFlag(cmd spells.Command) (string, bool) {
	if !identity.IsContainerRuntime(cmd.Bin) {
		return "", false
	}
	// DefaultArgs and TrailingArgs are argv on every no-args invocation, so a
	// flag in either is the same self-contradiction as one in Args.
	for _, a := range slices.Concat(cmd.Args, cmd.DefaultArgs, cmd.TrailingArgs) {
		switch {
		case a == "-d", a == "--detach", a == "--detach=true":
			return a, true
		case strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && len(a) > 1 && strings.ContainsRune(a[1:], 'd'):
			return a, true
		}
	}
	return "", false
}

// watchTools are the tools whose --watch (or -w) means a long-running watch loop.
// Scoped so a --watch that means something else elsewhere is not misread, and so
// the flag is checked against the effective tool even when run via a runner.
var watchTools = map[string]bool{
	"tsc": true, "vitest": true, "jest": true, "vite": true,
	"webpack": true, "rollup": true, "esbuild": true, "cargo-watch": true,
}

// watchFlag reports a watch flag on a command whose tool runs a watch loop. It
// looks at the bin and, for runners like npx/pnpm/yarn/bunx, the first tool
// argument, then requires an explicit --watch (the unambiguous long form).
func watchFlag(cmd spells.Command) (string, bool) {
	if !invokesWatchTool(cmd) {
		return "", false
	}
	// Same reach as detachFlag: a watch flag in the defaults hangs the no-args run.
	for _, a := range slices.Concat(cmd.Args, cmd.DefaultArgs, cmd.TrailingArgs) {
		if a == "--watch" || strings.HasPrefix(a, "--watch=") || a == "-w" {
			return a, true
		}
	}
	return "", false
}

// invokesWatchTool reports whether the command's effective tool is a known watcher,
// looking through common runners (npx, pnpm, yarn, bunx) to their first argument.
func invokesWatchTool(cmd spells.Command) bool {
	bin := identity.Basename(cmd.Bin)
	if watchTools[bin] {
		return true
	}
	switch bin {
	case "npx", "bunx", "pnpm", "yarn", "bun", "deno":
		for _, a := range cmd.Args {
			if strings.HasPrefix(a, "-") {
				continue // skip runner flags to reach the tool name
			}
			return watchTools[a]
		}
	}
	return false
}
