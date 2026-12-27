package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"time"

	"github.com/egladman/magus/cmd/magus/gen/flags"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/libs/clikit/exit"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/session"
)

// The attention queue: blocks waiting on a person (what agents raised, and the one
// command that closes one). Both subverbs live under sessionCommand.
//
// Discovery is automated and disposition is not, which is the whole shape of the
// feature (docs/design/judgment/manual-on-purpose.md). There is no expiry, no
// auto-dispose flag and no severity inference to add later: a request that magus
// could close by itself would not have needed a person, and the queue exists
// precisely for the ones that do.

// attentionRoot resolves the repository the queue belongs to. The dispatcher hands
// these subverbs the --root FLAG, which is empty unless somebody passed one: the queue
// loads no workspace, so nothing downstream resolves it. Left empty it would key the
// store on "", and every repository on the machine would share one queue that belongs
// to none of them.
func attentionRoot(root string) (string, error) {
	root = resolveRootOrEmpty(root)
	if root == "" {
		return "", fmt.Errorf("magus session: no magus workspace found from this directory, and the queue is per-repository, run it inside a workspace or name one with --root <path>")
	}
	return root, nil
}

type attentionListOutput struct {
	Requests []sessions.AttentionRequest `json:"requests"`
	Store    string                      `json:"store"`
}

func attentionList(ctx context.Context, root string, args []string) error {
	root, err := attentionRoot(root)
	if err != nil {
		return err
	}
	var af *flags.SessionAttentionFlags
	rest, err := commandParse("session attention", args, func(fs *flag.FlagSet) {
		af = flags.BindSessionAttention(fs)
		fs.Usage = func() { printRegisteredHelp(fs) }
	})
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return exit.Usagef("magus session attention: takes no arguments (got %q); close one request with `%s`", rest[0], hint.SessionDispose.With("<id>"))
	}

	dir, err := sessions.Dir(root)
	if err != nil {
		return err
	}
	fold, err := session.ReadAll(ctx, dir)
	if err != nil {
		return err
	}
	open := sessions.AttentionQueue(fold)

	// -q answers the question instead of printing it, before the output format is even
	// resolved: the caller asked for no output, so the format it would have used cannot
	// matter. exit.Reported carries the status without a message, because an empty queue is
	// the GOOD state and printing an error for it would train people to ignore the
	// command that reports a real block.
	if global.quiet {
		if len(open) == 0 {
			return exit.Reported(exit.Failure)
		}
		return nil
	}

	requests := open
	if af.All {
		requests = sessions.Attention(fold)
	}

	opts, err := outputOptionsOrDefault()
	if err != nil {
		return err
	}
	switch opts.Format {
	case outputText:
		if err := sessions.RenderAttentionText(os.Stdout, open, dir); err != nil {
			return err
		}
		if af.All {
			renderAnswered(os.Stdout, requests)
		}
		return nil
	case outputName:
		names := make([]string, 0, len(requests))
		for _, req := range requests {
			names = append(names, req.ID)
		}
		return emitNames(os.Stdout, names)
	case outputJSON, outputJSONL, outputTemplate, outputYAML:
	}
	return emitFormatted(opts, attentionListOutput{Requests: requests, Store: dir})
}

// renderAnswered prints the disposed requests of all, oldest first, under the open
// queue. Each keeps its question beside the reason it closed with, flattened to a line;
// -o json carries both verbatim.
func renderAnswered(w io.Writer, all []sessions.AttentionRequest) {
	answered := slices.DeleteFunc(slices.Clone(all), func(req sessions.AttentionRequest) bool { return !req.Disposed })
	if len(answered) == 0 {
		fmt.Fprintln(w, "\nno answered requests: nobody has disposed one")
		return
	}
	now := time.Now()
	fmt.Fprintf(w, "\n%d answered request(s), oldest first:\n", len(answered))
	for _, req := range answered {
		fmt.Fprintf(w, "%s  answered %s ago, raised by %s, lease %s\n",
			req.ID,
			orDash(sessions.FormatDur(now.Sub(time.UnixMilli(req.DisposedMs)))),
			orDash(req.Source),
			orDash(req.Lease))
		fmt.Fprintf(w, "  asked:  %s\n", sessions.OneLine(req.Message))
		fmt.Fprintf(w, "  reason: %s\n", orDash(sessions.OneLine(req.Note)))
	}
}

func attentionDispose(ctx context.Context, root string, args []string) error {
	root, err := attentionRoot(root)
	if err != nil {
		return err
	}
	var reason string
	rest, err := commandParse("session dispose", args, func(fs *flag.FlagSet) {
		fs.StringVar(&reason, "reason", "", "Record why the request is being closed, alongside the disposition")
		fs.Usage = func() {
			fmt.Fprintln(os.Stderr, "Usage: magus session dispose <id> [-reason <text>]")
			fmt.Fprintln(os.Stderr, "")
			fmt.Fprintln(os.Stderr, "Close one open request. The disposition is appended to the session store,")
			fmt.Fprintln(os.Stderr, "so every worktree of this repo sees the request close. A request closes")
			fmt.Fprintln(os.Stderr, "once: disposing an already-closed id is an error, not a second closure.")
			fmt.Fprintln(os.Stderr, "")
			fmt.Fprintln(os.Stderr, "<id> may be any unambiguous prefix of a request id, the way a short")
			fmt.Fprintln(os.Stderr, "revision names a commit. An ambiguous prefix is refused and lists what it")
			fmt.Fprintln(os.Stderr, "matched.")
			fmt.Fprintln(os.Stderr, "")
			fmt.Fprintln(os.Stderr, "Flags (global flags also accepted, see `magus -h`):")
			printOwnDefaults(fs)
		}
	})
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return exit.Usagef("magus session dispose: needs exactly one request id (got %d); run `%s` to list the open ids", len(rest), hint.SessionAttention.String())
	}

	// Disposing closes a request that exists to reach a PERSON (docs/design/judgment/manual-on-purpose.md,
	// "Manual on purpose"): an agent answering its own block, or another agent's,
	// removes the person the queue exists to reach. The guard denies this outright
	// (rule agent-sign-off), but it fails OPEN where it is not wired, the same gap
	// --ack closed this way first (diff.go).
	if err := requirePerson(ctx, "session dispose records that a person closed this request"); err != nil {
		return err
	}

	dir, err := sessions.Dir(root)
	if err != nil {
		return err
	}
	req, err := sessions.DisposeRequest(ctx, dir, rest[0], reason, session.InvocationStart{
		Origin:    localOrigin(ctx, jobtypes.EntryPointCLI),
		Workspace: root,
		Version:   version,
	})
	if err != nil {
		return sessions.DisposeError(err, rest[0], dir)
	}
	if err := jobs.ReleaseRequestDisposed(ctx, root, req); err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("disposed %s, but its holder's row still carries it", req.ID), attr.Error(err), attr.Unchecked())
	}

	opts, err := outputOptionsOrDefault()
	if err != nil {
		return err
	}
	if opts.Format != outputText {
		return emitRecord(opts, req, []string{req.ID})
	}
	fmt.Fprintf(os.Stdout, "disposed %s, open %s, raised by %s from invocation %s\n",
		req.ID,
		orDash(sessions.FormatDur(time.Since(time.UnixMilli(req.OpenedMs)))),
		orDash(req.Source),
		req.Invocation)
	fmt.Fprintf(os.Stdout, "  %s\n", sessions.OneLine(req.Message))
	if reason != "" {
		fmt.Fprintf(os.Stdout, "  reason: %s\n", reason)
	}
	return nil
}

// resolveRootOrEmpty resolves the repository a per-repository store belongs to,
// falling back to workspace discovery when the caller passed no --root.
//
// notify runs with no workspace loaded (it has to work from a hook, in whatever
// directory the agent happens to be in), so root arrives empty unless --root was
// passed. Left that way, every caller would key the store on nothing and share one
// bogus queue across every repository on the machine. An unresolvable root returns
// empty, which the caller reads as "not in a repository".
func resolveRootOrEmpty(root string) string {
	if root != "" {
		return root
	}
	resolved, err := workspace.FindRoot("")
	if err != nil {
		return ""
	}
	return resolved
}
