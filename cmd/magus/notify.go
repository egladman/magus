package main

import (
	"context"
	"flag"
	"fmt"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/log/attr"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/egladman/magus/cmd/magus/gen/flags"
	"github.com/egladman/magus/internal/commands"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/sessions"
	"github.com/egladman/magus/libs/clikit/exit"
	"github.com/egladman/magus/libs/clikit/output"
	"github.com/egladman/magus/types"
)

// notifyCommand turns one attention event into a stable types.Event record. It is a
// local command: a notification belongs on the caller's desktop, never on a
// server host. A producer sends either the canonical JSON envelope or plain
// text on stdin. A host-specific wrapper is responsible for shaping its own
// event before it crosses this boundary.
//
// Notification delivery is deliberately best effort. Hosts must be able to
// invoke this from a hook without a missing desktop notifier breaking the agent
// session that the notification is meant to help.
//
// An event that means the work has stopped until a person acts also opens a durable
// request `magus session attention` lists. This is the one door a caller raises one
// through; magus files others itself, such as a stalled lease.
func notifyCommand(ctx context.Context, root string, in io.Reader, out io.Writer, args []string) error {
	fset := flag.NewFlagSet("session notify", flag.ContinueOnError)
	bindDisplayFlags(fset)
	nf := flags.BindSessionNotify(fset)
	fset.Usage = func() { notifyUsage(os.Stderr) }
	if err := fset.Parse(commands.ReorderFlagsFirst(fset, args)); err != nil {
		return err
	}
	if len(fset.Args()) != 0 {
		return exit.Usagef("magus session notify: takes no positional arguments (read the event from stdin)")
	}
	opts, err := output.Parse(global.output)
	if err != nil {
		return err
	}

	body, readError := io.ReadAll(in)
	if readError != nil {
		return fmt.Errorf("magus session notify: read stdin: %w", readError)
	}

	ev := sessions.EventFromStdin(ctx, body)
	demoted := demotedEnvelope(ev)
	if nf.Outcome != "" {
		ev.Outcome = sessions.ClassifyOutcome(nf.Outcome)
	} else {
		ev.Outcome = sessions.ClassifyOutcome(string(ev.Outcome))
	}
	sessions.NormalizeEvent(&ev)

	var (
		id   string
		held bool
	)
	if !demoted {
		id, held, err = jobs.FileAttention(ctx, resolveRootOrEmpty(root), ev, localOrigin(ctx, jobtypes.EntryPointHook), version, jobPlace)
		if err != nil {
			slog.With(attr.Component("session notify")).Warn(fmt.Sprintf("the attention request was not recorded, so `%s` will not list it", hint.SessionAttention.String()),
				attr.Error(err))
		}
	}

	// A repeat of a block the queue already holds would ask for a yes on it twice.
	if nf.Desktop && !held {
		_ = raiseDesktop(ctx, ev)
	}

	switch opts.Format {
	case outputText:
		title, message := sessions.RenderNotification(ev)
		fmt.Fprintf(out, "%s: %s\n", title, message)
		if id != "" {
			state := "opened"
			if held {
				state = "was already open"
			}
			fmt.Fprintf(out, "request %s %s; once a person disposes it, `%s` lists it with the reason they gave\n", id, state, hint.SessionAttention.With("--all"))
		}
		return nil
	case outputName:
		return emitNames(os.Stdout, []string{string(ev.Outcome)})
	case outputJSON, outputJSONL, outputTemplate, outputYAML:
	}
	return writeFormatted(out, opts, ev)
}

func notifyUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: magus session notify [--outcome <vocab>] [--desktop]")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Raise one canonical attention event. Input may be plain text, a complete")
	fmt.Fprintln(w, "types.Event JSON envelope. --desktop additionally raises an OS notification.")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "An event whose outcome is waiting or permission also opens a durable request")
	fmt.Fprintf(w, "in this repository, which `%s` lists and only a person closes.\n", hint.SessionAttention.String())
	fmt.Fprintf(w, "Its id is printed, and `%s` shows the reason it was closed with.\n", hint.SessionAttention.With("--all"))
	fmt.Fprintln(w, "A repeat of a request the queue already holds does not raise another desktop")
	fmt.Fprintln(w, "notification. A failure still does.")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "A request is keyed on source.id when the event carries one. Plain text carries")
	fmt.Fprintln(w, "none, so its request is keyed on the job the caller acts under, and failing")
	fmt.Fprintln(w, "that on the checkout, which the command then says. A JSON object that is not a")
	fmt.Fprintln(w, "complete envelope opens none.")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Examples:")
	fmt.Fprintf(w, "  printf '%%s\\n' 'needs approval' | magus session notify --outcome permission --desktop\n")
	fmt.Fprintf(w, "  printf '%%s\\n' '{\"outcome\":\"permission\",\"source\":{\"kind\":\"agent\"},\"message\":\"needs approval\"}' | magus session notify --desktop\n")
}

// demotedEnvelope reports a body [sessions.EventFromStdin] took for a JSON envelope and
// could not use, read before the event is normalized. It warned that no request opens:
// a host's raw hook payload is not a question.
func demotedEnvelope(ev types.Event) bool {
	return ev.Source.Kind == "" && strings.HasPrefix(ev.Message, "{")
}

// raiseDesktop posts the OS notification. Tests replace it; production calls
// [raiseDesktopNotification].
var raiseDesktop = raiseDesktopNotification

func raiseDesktopNotification(ctx context.Context, ev types.Event) error {
	title, body := sessions.RenderNotification(ev)
	switch runtime.GOOS {
	case "darwin":
		return exec.CommandContext(ctx, "osascript", "-e", `on run argv
	display notification item 1 of argv with title item 2 of argv
end run`, body, title).Run()
	case "linux":
		return exec.CommandContext(ctx, "notify-send", title, body).Run()
	}
	return nil
}
