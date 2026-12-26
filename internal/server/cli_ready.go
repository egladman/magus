package server

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/proc"
	sysPID "github.com/egladman/magus/internal/sys/pid"
)

// ReapSpawned kills a server this process spawned but never got a working socket out of.
// Without it every failure path leaks the process: with console.enabled=false the wait
// times out by construction, so each attempt left one more running.
//
// It checks WHO it is about to kill. The pid was Release()d to detach the child, so
// this process is not its parent any more and the number is free for reuse the moment
// it exits, and the callers reach here precisely when something went wrong, which is
// when that is likeliest. A server answering on sock under a different pid means ours
// is already gone and the number belongs to somebody else now. An empty sock skips that
// half and checks liveness only, for a caller with no socket address to ask.
//
// os.FindProcess rather than the spawned handle, which was Release()d.
func ReapSpawned(ctx context.Context, pid int, sock string) {
	if !sysPID.Alive(pid) {
		return
	}
	if sock != "" {
		if st, err := proc.QueryStatus(ctx, sock); err == nil && st.ParentPID != 0 && st.ParentPID != pid {
			// Somebody else's server owns the socket, so ours exited and this pid is no
			// longer ours to kill.
			return
		}
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return
	}
	_ = p.Kill() // the child may have exited already, which is what reaping wants
}

// waitServerReady polls the server socket until it answers a status query or the timeout
// elapses. A successful status round-trip is the readiness signal: the socket is bound and
// the server is accepting, so a script that chained on `server start` can proceed.
func waitServerReady(ctx context.Context, addr string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if _, err := proc.QueryStatus(ctx, addr); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("server did not become ready within %s", timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// IsServerRun reports whether a `server` argv runs a server, here or detached. That is
// `start` without a help flag, or a leading foreground flag ForegroundFlag reads.
func IsServerRun(subArgs []string) bool {
	if len(subArgs) == 0 {
		return false
	}
	if subArgs[0] == hint.ServerStart.Leaf() {
		return !isServerStartHelp(subArgs)
	}
	_, set := ForegroundFlag(subArgs[:1])
	return set
}

// isServerStartHelp reports whether `server start` was invoked only to print usage. subArgs
// starts with "start"; a help token after it means the caller wants the flag list, not a
// server, so startup skips the auto-background handoff and lets the normal dispatch print it.
func isServerStartHelp(subArgs []string) bool {
	for _, a := range subArgs[1:] {
		if a == "-h" || a == "--help" || a == "help" {
			return true
		}
	}
	return false
}

// WantsForeground reads --foreground before the formal flag parse, so the
// backgrounding decision is made in startup().
func WantsForeground(args []string) bool {
	on, set := ForegroundFlag(args)
	return set && on
}

// ForegroundFlag reads the foreground flag in args as the flag parser does:
// -foreground, --foreground=<bool> and --no-foreground, the last one winning.
// set is false when args name none. Nothing past -- is read. A value that is no
// bool is left for the formal parse to refuse.
func ForegroundFlag(args []string) (on, set bool) {
	for _, a := range args {
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") {
			continue
		}
		name, value, joined := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-"), "=")
		switch {
		case name == "foreground" && !joined:
			on, set = true, true
		case name == "foreground":
			if v, err := strconv.ParseBool(value); err == nil {
				on, set = v, true
			}
		case name == "no-foreground" && !joined:
			on, set = false, true
		}
	}
	return on, set
}
