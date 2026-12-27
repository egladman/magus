package sessions

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/libs/safetyscissors/session"
	"github.com/egladman/magus/state"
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
	base, err := state.Base()
	if err != nil {
		return "", fmt.Errorf("sessions: resolve state dir, set XDG_STATE_HOME to a writable absolute path: %w", err)
	}
	dir, err := state.Dir(base, "sessions", root)
	if err != nil {
		return "", fmt.Errorf("sessions: %w", err)
	}
	return dir, nil
}

// SkillGate returns the gate holding the skills the agent keyed by key has loaded in the repository behind root.
func SkillGate(root, key string) (hint.Gate, error) {
	base, err := state.Base()
	if err != nil {
		return hint.Gate{}, err
	}
	dir, err := state.Dir(base, "skills", root)
	if err != nil {
		return hint.Gate{}, err
	}
	return hint.NewGate(dir, key), nil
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
