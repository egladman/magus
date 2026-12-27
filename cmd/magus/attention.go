package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"slices"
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
	var closedToo *bool
	rest, err := commandParse(name, args, func(fs *flag.FlagSet) {
		if name == "session attention ls" {
			closedToo = &flags.BindSessionAttentionLs(fs).All
		} else {
			closedToo = &flags.BindSessionAttention(fs).All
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
	all := sessions.Attention(fold)
	unfiled := unfiledRequests(ctx, root, all)
	open := byAge(sessions.AttentionQueue(fold), unfiled)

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
	if *closedToo {
		listed = byAge(all, unfiled)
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
		if *closedToo {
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

// raisedSource is the source label internal/jobs gives a request raised through
// Session.raise. It feeds the request's id, so a row listed here before it is filed keeps
// its id once it is.
const raisedSource = "magus/raise"

// unfiledRequest is e, a raise no hook filed, as the row it would be.
func unfiledRequest(e jobs.Emission) sessions.AttentionRequest {
	summary := strings.TrimSpace(e.Raise.Summary)
	return sessions.AttentionRequest{
		ID:       sessions.RequestID(e.Root, sessions.AttentionOpen{Source: raisedSource, Where: e.Root, Message: summary}),
		OpenedMs: e.Time,
		Outcome:  string(types.OutcomeWaiting),
		Severity: string(types.SeverityWarning),
		Source:   raisedSource,
		Where:    e.Root,
		Message:  summary,
		Detail:   e.Raise.Detail,
		Options:  e.Raise.Options,
		Evidence: e.Raise.Evidence,
		Origin:   types.AttentionOrigin{Unverified: true},
	}
}

// pendingAttention is what root's repository holds unfiled. One that does not read is
// reported and left out.
func pendingAttention(ctx context.Context, root string) []jobs.Emission {
	pending, err := jobs.PendingAttention(ctx, root)
	if err != nil {
		slog.WarnContext(ctx, "a raised request may be missing here, because what was raised could not all be read", attr.Error(err), attr.Unchecked())
	}
	return pending
}

// unfiledRequests are the raises no hook filed, one row per request, without those filed
// already holds open. It reports each withdrawal still waiting on an open request.
func unfiledRequests(ctx context.Context, root string, filed []sessions.AttentionRequest) []sessions.AttentionRequest {
	var rows []sessions.AttentionRequest
	open := func(id string) bool {
		req, ok := sessions.Latest(filed, id)
		if !ok || req.Closed() {
			_, ok = sessions.Latest(rows, id)
		}
		return ok
	}
	for _, e := range pendingAttention(ctx, root) {
		if e.Raise == nil {
			if open(e.Withdraw) {
				slog.WarnContext(ctx, fmt.Sprintf("a withdrawal of %s is not applied, since no hook filed it as the raiser's, so the request stays open", e.Withdraw), attr.Notice(""))
			}
			continue
		}
		if row := unfiledRequest(e); !open(row.ID) {
			rows = append(rows, row)
		}
	}
	return rows
}

// byAge joins filed and unfiled, the oldest first.
func byAge(filed, unfiled []sessions.AttentionRequest) []sessions.AttentionRequest {
	joined := slices.Concat(filed, unfiled)
	slices.SortStableFunc(joined, func(a, b sessions.AttentionRequest) int { return cmp.Compare(a.OpenedMs, b.OpenedMs) })
	return joined
}

// fileUnfiled files the raises waiting under the request ref names, so a person can answer
// it, and returns its id, or ref when none waits. Filed as this command's, they stay
// unverified.
func fileUnfiled(ctx context.Context, root, dir, ref string) (string, error) {
	waiting := map[string][]string{}
	var ids []string
	for _, e := range pendingAttention(ctx, root) {
		if e.Raise != nil {
			id := unfiledRequest(e).ID
			waiting[id] = append(waiting[id], e.Nonce)
			ids = append(ids, id)
		}
	}
	if ref == "" || len(ids) == 0 {
		return ref, nil
	}
	fold, err := session.ReadAll(ctx, dir)
	if err != nil {
		return "", err
	}
	for _, req := range sessions.Attention(fold) {
		ids = append(ids, req.ID)
	}
	slices.Sort(ids)
	named := slices.DeleteFunc(slices.Compact(ids), func(id string) bool { return !strings.HasPrefix(id, ref) })
	if slices.Contains(named, ref) {
		named = []string{ref}
	}
	if !slices.ContainsFunc(named, func(id string) bool { return len(waiting[id]) > 0 }) {
		return ref, nil
	}
	if len(named) > 1 {
		return "", &sessions.AmbiguousRequestError{Prefix: ref, Candidates: named}
	}
	loc, err := jobPlace(root)
	if err != nil {
		return "", err
	}
	by := jobs.AttentionCaller{Origin: localOrigin(ctx, jobtypes.EntryPointCLI)}
	for _, nonce := range waiting[named[0]] {
		if _, err := jobs.FileEmitted(ctx, loc, nonce, by, outputsIn(root)); err != nil {
			return "", fmt.Errorf("file the waiting request %s: %w", named[0], err)
		}
	}
	return named[0], nil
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
	id, err := fileUnfiled(ctx, root, dir, rest[0])
	if err != nil {
		return sessions.DisposeError(err, rest[0], dir)
	}
	req, err := sessions.DisposeRequest(ctx, dir, id, rest[1], session.InvocationStart{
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
