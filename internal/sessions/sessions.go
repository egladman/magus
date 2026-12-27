package sessions

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/libs/xdg"
	"github.com/egladman/magus/state"
	"github.com/egladman/magus/vcs"
)

// The invocation store is repository-scoped and spans worktrees. The execution journal is per
// run, and the activity trail is per machine.

// Dir resolves the per-repository session store,
// <XDG state>/magus/sessions/<repo-basename>-<hash12>.
//
// The hash keys on repository IDENTITY rather than the checkout path, which is the
// whole point: every worktree AND every clone of one repo resolves to the same
// directory, so a session started in one is visible from another. Keyed through
// state.Dir so it agrees with every other per-repo store about what a repo is.
func Dir(root string) (string, error) {
	base, err := xdg.StateDir()
	if err != nil {
		return "", fmt.Errorf("sessions: resolve state dir, set XDG_STATE_HOME to a writable absolute path: %w", err)
	}
	id, legacy := vcs.StateKeys(root)
	dir, err := state.Dir(base, "sessions", id, legacy)
	if err != nil {
		return "", fmt.Errorf("sessions: %w", err)
	}
	return dir, nil
}

// StoreConfig is the [session.Config] every magus writer of the store at dir opens with:
// [session.DefaultRetention], and a prune error logged as a warning, since housekeeping
// never fails a command.
func StoreConfig(dir, invocation string, start session.InvocationStart) session.Config {
	return session.Config{
		Dir: dir, Invocation: invocation, Start: start,
		Retention:   session.DefaultRetention,
		PruneErrors: warnPrune,
	}
}

func warnPrune(ctx context.Context, err error) {
	slog.With(attr.Component("magus")).WarnContext(ctx, "the session store could not prune itself; it keeps growing until a later prune succeeds", attr.Error(err))
}

// openWriter is [session.Open] with the attention tie every magus writer prunes with.
func openWriter(ctx context.Context, dir, invocation string, start session.InvocationStart) (*session.Writer, error) {
	return session.Open(ctx, StoreConfig(dir, invocation, start), session.WithTie(AttentionTie()))
}
