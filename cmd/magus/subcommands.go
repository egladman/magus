package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/egladman/magus/internal/commands"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/interactive"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/libs/clikit/command"
	"github.com/egladman/magus/libs/clikit/exit"
)

func dispatchSub(ctx context.Context, root string, rc runConfig, sub string, subArgs []string) error {
	if r := command.Resolve(commands.Root.Spec.Command, []string{sub}); len(r.Chain) == 0 {
		slog.ErrorContext(ctx, fmt.Sprintf("unknown subcommand %q", sub), attr.Notice(""), attr.Component("magus"))
		if suggestion := hint.Nearest(sub, knownSubcommands); suggestion != "" {
			interactive.Hint(ctx, fmt.Sprintf("did you mean %q?", suggestion))
		}
		unknownSubcommandUsage()
		return exit.Reported(exit.Usage)
	}
	switch sub {
	case "ls":
		return ls(ctx, root, subArgs)
	case "describe":
		return describeCommand(ctx, root, subArgs)
	case "run":
		return runTarget(ctx, root, rc, subArgs)
	case "x":
		return x(ctx, root, rc, subArgs)
	case "where":
		return whereCommand(ctx, root, subArgs)
	case "affected":
		return affected(ctx, root, rc, subArgs)
	case "query":
		return queryCommand(ctx, root, subArgs)
	case "explain":
		return explainCommand(ctx, root, subArgs)
	case "refs":
		return refsCommand(ctx, root, subArgs)
	case "graph":
		return graphCommand(ctx, root, subArgs)
	case "spell":
		return spellCommand(ctx, root, subArgs)
	case "watch":
		return watchCommand(ctx, root, rc, subArgs)
	case "events":
		return eventsCommand(ctx, root, subArgs)
	case "clean":
		return cleanCommand(ctx, root, subArgs)
	case "vcs":
		return vcsCommand(ctx, root, rc, subArgs)
	case "queue":
		return queueCommand(ctx, root, subArgs)
	case "doctor":
		return doctorCommand(ctx, root, subArgs)
	case "config":
		return configCommand(ctx, root, globalCfg, subArgs)
	case "session":
		return sessionCommand(ctx, root, subArgs)
	case "shell":
		return shellCommand(ctx, subArgs)
	case "job":
		return jobCommand(ctx, root, subArgs)
	case "notes":
		return notesCommand(ctx, root, subArgs)
	case "diff":
		return diffCommand(ctx, root, subArgs)
	case "server":
		return serverCommand(ctx, root, subArgs)
	case "mcp":
		return mcpCommand(ctx, root, subArgs)
	case "init":
		return initCommand(ctx, root, subArgs)
	case "agent":
		return agentCommand(ctx, root, subArgs)
	case "self":
		return selfCommand(ctx, root, subArgs)
	case "buzz":
		return buzzCommand(ctx, root, subArgs)
	default:
		return fmt.Errorf("magus %s: commands.Root declares it, but dispatch routes it nowhere", sub)
	}
}

// knownSubcommands is the dispatcher's set, read from the registry so it cannot
// disagree with help, the man pages or the completions.
var knownSubcommands = func() []string {
	names := make([]string, 0, len(commands.Root.Spec.Children)+1)
	for _, c := range commands.Root.Spec.Children {
		names = append(names, c.Name)
	}
	return append(names, commands.Help.Name)
}()

// childWords are the words help lists under c, for a usage line or error that
// must not drift from the declaration.
func childWords(c command.Command) []string {
	visible := c.Visible().Children
	names := make([]string, len(visible))
	for i, child := range visible {
		names[i] = child.Name
	}
	return names
}

func unknownSubcommandUsage() {
	fmt.Fprintln(os.Stderr, "")
	usage()
}
