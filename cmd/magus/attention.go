package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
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
	"github.com/egladman/magus/types"
)

// The attention queue: blocks waiting on a person (what agents raised, and the one
// command that answers one). Both subverbs live under attentionCommand.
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

// attentionCommand routes `session attention`. With no subcommand it lists, the way
// `magus session` does, so a leading flag belongs to ls.
func attentionCommand(ctx context.Context, root string, args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return attentionList(ctx, root, "session attention", args)
	}
	switch args[0] {
	case "ls":
		return attentionList(ctx, root, "session attention ls", args[1:])
	case "answer":
		return attentionAnswer(ctx, root, args[1:])
	}
	return exit.Usagef("magus session attention: unknown subcommand %q (want ls or answer); with no subcommand it lists the open requests", args[0])
}

type attentionListOutput struct {
	Requests []types.AttentionRequest `json:"requests"`
	Store    string                   `json:"store"`
}

// attentionList lists the queue under name, the command path it was reached by. The bare
// form and ls each declare the flag on their own entry of the command tree.
func attentionList(ctx context.Context, root, name string, args []string) error {
	root, err := attentionRoot(root)
	if err != nil {
		return err
	}
	var all *bool
	rest, err := commandParse(name, args, func(fs *flag.FlagSet) {
		if name == "session attention ls" {
			all = &flags.BindSessionAttentionLs(fs).All
		} else {
			all = &flags.BindSessionAttention(fs).All
		}
		fs.Usage = func() { printRegisteredHelp(fs) }
	})
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return exit.Usagef("magus session attention: ls takes no arguments (got %q); answer one request with `%s`", rest[0], hint.SessionAnswer.With("<id>", "<text>"))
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

	listed := open
	if *all {
		listed = sessions.Attention(fold)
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
		if *all {
			sessions.RenderClosedText(os.Stdout, listed)
		}
		return nil
	case outputName:
		names := make([]string, 0, len(listed))
		for _, req := range listed {
			names = append(names, req.ID)
		}
		return emitNames(os.Stdout, names)
	case outputJSON, outputJSONL, outputTemplate, outputYAML:
	}
	records := make([]types.AttentionRequest, 0, len(listed))
	for _, req := range listed {
		records = append(records, req.Record())
	}
	return emitFormatted(opts, attentionListOutput{Requests: records, Store: dir})
}

func attentionAnswer(ctx context.Context, root string, args []string) error {
	root, err := attentionRoot(root)
	if err != nil {
		return err
	}
	rest, err := commandParse("session attention answer", args, func(fs *flag.FlagSet) {
		fs.Usage = func() { printRegisteredHelp(fs) }
	})
	if err != nil {
		return err
	}
	if len(rest) != 2 {
		return exit.Usagef("magus session attention answer: needs a request id and the answer as one argument (got %d); quote the text, and run `%s` to list the open ids", len(rest), hint.SessionAttention.String())
	}

	// Answering closes a request that exists to reach a PERSON (docs/design/judgment/manual-on-purpose.md,
	// "Manual on purpose"): an agent answering its own block, or another agent's,
	// removes the person the queue exists to reach. The guard denies this outright
	// (rule agent-sign-off), but it fails OPEN where it is not wired, the same gap
	// --ack closed this way first (diff.go).
	if err := requirePerson(ctx, "session attention answer records that a person answered this request"); err != nil {
		return err
	}

	dir, err := sessions.Dir(root)
	if err != nil {
		return err
	}
	req, err := sessions.DisposeRequest(ctx, dir, rest[0], rest[1], session.InvocationStart{
		Origin:    localOrigin(ctx, jobtypes.EntryPointCLI),
		Workspace: root,
		Version:   version,
	})
	if err != nil {
		return sessions.DisposeError(err, rest[0], dir)
	}
	if err := jobs.ReleaseRequestDisposed(ctx, root, req); err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("answered %s, but its holder's row still carries it", req.ID), attr.Error(err), attr.Unchecked())
	}

	opts, err := outputOptionsOrDefault()
	if err != nil {
		return err
	}
	if opts.Format != outputText {
		return emitRecord(opts, req.Record(), []string{req.ID})
	}
	fmt.Fprintf(os.Stdout, "answered %s, open %s, raised by %s from invocation %s\n",
		req.ID,
		orDash(sessions.FormatDur(time.Since(time.UnixMilli(req.OpenedMs)))),
		orDash(req.Source),
		req.Invocation)
	fmt.Fprintf(os.Stdout, "  asked:  %s\n", sessions.OneLine(req.Message))
	fmt.Fprintf(os.Stdout, "  answer: %s\n", sessions.OneLine(rest[1]))
	if req.Answer != nil && req.Answer.Option != "" {
		fmt.Fprintf(os.Stdout, "  option: %s\n", req.Answer.Option)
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
