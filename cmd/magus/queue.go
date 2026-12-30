package main

// magus queue: the merge queue's verbs. The queue is internal/queue; this file reads
// flags, opens what each step needs, and hands over.

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus"
	"github.com/egladman/magus/cmd/magus/gen/flags"
	"github.com/egladman/magus/internal/config"
	jobstore "github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/queue"
	"github.com/egladman/magus/internal/queue/client"
	"github.com/egladman/magus/internal/queue/provider"
	"github.com/egladman/magus/internal/queue/types"
	"github.com/egladman/magus/libs/clikit/exit"
	"github.com/egladman/magus/libs/clikit/output"
	codecjson "github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/secrets"
	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/libs/xdg"
	"github.com/egladman/magus/std"
	magustypes "github.com/egladman/magus/types"
)

// queueDownloads makes the artifact downloads of `apply run:`; nil is the queue's
// default client.
var queueDownloads *http.Client

// queueOpenVCS opens the checkout every verb works in.
var queueOpenVCS = client.OpenVCS

// describeRerunFlags are the describe flags a retry line carries over.
var describeRerunFlags = []string{flags.FlagQueueDescribeProvider, flags.FlagQueueDescribeBase, flags.FlagQueueDescribeStatusContext,
	flags.FlagQueueDescribeRemote, flags.FlagQueueDescribeVCS}

// queueEnv is what every verb shares: the checkout and the standard streams.
type queueEnv struct {
	root   string // the global --root as given, "" when it was not
	dir    string // absolute
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
}

func queueCommand(ctx context.Context, root string, args []string) error {
	return runQueue(ctx, root, args, os.Stdin, os.Stdout, os.Stderr)
}

func runQueue(ctx context.Context, root string, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		queueUsage(stderr)
		return exit.Usagef("magus queue: a subcommand is required (want describe, ls, plan, validate, gate, apply, or reviews)")
	}
	dir := root
	if dir == "" {
		dir = "."
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("magus queue: --root %s: %w", dir, err)
	}
	e := &queueEnv{root: root, dir: abs, stdin: stdin, stdout: stdout, stderr: stderr}
	var verb func(context.Context, *queueEnv, []string) error
	switch args[0] {
	case "describe":
		verb = queueDescribe
	case "ls":
		verb = queueLs
	case "plan":
		verb = queuePlan
	case "validate":
		verb = queueValidate
	case "gate":
		verb = queueGate
	case "apply":
		verb = queueApply
	case "reviews":
		verb = queueReviews
	case "-h", "--help", "help":
		queueUsage(stdout)
		return nil
	default:
		return exit.Usagef("magus queue: unknown subcommand %q (want describe, ls, plan, validate, gate, apply, or reviews)", args[0])
	}
	err = verb(ctx, e, args[1:])
	if err == nil || errors.Is(err, flag.ErrHelp) || exit.Code(err) == exit.Usage {
		return err
	}
	return fmt.Errorf("magus queue %s: %w", args[0], err)
}

func queueUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: magus queue <subcommand> [flags]")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Subcommands:")
	fmt.Fprintln(w, "  describe  ask the provider what it supports and what wiring the queue up still takes; prints the steps, or a mergequeue.capabilities/v1alpha1 document with -o json")
	fmt.Fprintln(w, "  ls        ask the provider for the changes carrying merge intent; prints a mergequeue.changes/v1alpha1 document")
	fmt.Fprintln(w, "  plan      check approval, find stacks, drop what conflicts with the base, partition by affected set")
	fmt.Fprintln(w, "  validate  build a candidate per change and run the command after -- in each, writing each verdict as it is decided (read access only)")
	fmt.Fprintln(w, "  gate      run a command in a checkout of HEAD boxed and sandboxed as validate runs its command")
	fmt.Fprintln(w, "  apply     rebuild and merge the green verdicts <source> holds (holds the write credential; runs no change's code)")
	fmt.Fprintln(w, "  reviews   say whether each approval on a change carries over the change since it; --dismiss dismisses the rest")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "The checkout is the one at the global --root, and relative paths resolve against it.")
	fmt.Fprintln(w, "Every subcommand prints JSONL events (mergequeue.event/v1alpha1) on stdout.")
	fmt.Fprintln(w, "Run `magus queue <subcommand> -h` for its own flags.")
}

// path resolves a relative path argument against the checkout, as --root promises.
func (e *queueEnv) path(p string) string {
	if p == "" || p == "-" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(e.dir, p)
}

// queueParse parses one verb's flags, bound by bind, and exactly the operands named,
// returning them in order; a last operand named "<name>..." takes every one left. Its
// usage lists the verb's own flags; magus's global flags apply as everywhere.
func queueParse[F any](e *queueEnv, verb, usage string, args []string, bind func(*flag.FlagSet) F, operands ...string) (F, []string, *flag.FlagSet, error) {
	var (
		flags F
		set   *flag.FlagSet
	)
	got, err := commandParse("queue "+verb, args, func(fs *flag.FlagSet) {
		set, flags = fs, bind(fs)
		fs.SetOutput(e.stderr)
		fs.Usage = func() {
			// nodisplayflags: this set only prints the verb's own flags in its usage; the
			// set that parses is commandParse's, which binds them.
			own := flag.NewFlagSet("queue "+verb, flag.ContinueOnError)
			own.SetOutput(e.stderr)
			bind(own)
			fmt.Fprintln(e.stderr, "Usage: "+usage)
			fmt.Fprintln(e.stderr, "\nFlags (magus's global flags apply too; see magus -h):")
			printOwnDefaults(own)
			if verb == "apply" {
				fmt.Fprint(e.stderr, "\n"+queue.SourceUsage)
			}
		}
	})
	if err != nil {
		return flags, nil, nil, err
	}
	variadic := len(operands) > 0 && strings.HasSuffix(operands[len(operands)-1], "...")
	switch {
	case len(got) > len(operands) && !variadic:
		return flags, nil, nil, exit.Usagef("magus queue %s: unexpected argument %q", verb, got[len(operands)])
	case len(got) < len(operands):
		return flags, nil, nil, exit.Usagef("magus queue %s: missing <%s>", verb, operands[len(got)])
	}
	return flags, got, set, nil
}

func flagGiven(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

// open opens the checkout.
func (e *queueEnv) open(ctx context.Context, remote, backend string) (magustypes.VCSDriver, queue.Clone, error) { //nolint:ireturn // the VCS driver is picked by detection at runtime
	drv, err := queueOpenVCS(ctx, e.dir, backend, remote)
	return drv, queue.Clone{Root: e.dir, Remote: remote}, err
}

// carryPolicy is the checkout's own queue.carry_approvals. The user-global tier is left
// out: a policy set on one machine would loosen review in every workspace it touches.
func (e *queueEnv) carryPolicy() (types.CarryPolicy, error) {
	cfg, err := config.LoadWorkspaceOnly(e.dir)
	if err != nil {
		return nil, err
	}
	return cfg.Queue.CarryApprovals.Policy(), nil
}

func (e *queueEnv) openProvider(ctx context.Context, spec string) (*provider.Script, error) {
	if !provider.IsBuiltin(spec) {
		spec = e.path(spec)
	}
	return provider.Open(ctx, spec)
}

// openInspector uses the external command when supplied. Otherwise it opens the
// magus workspace at the checkout to compute affected sets for target.
// It also returns the sandbox declaration of every spell the workspace's projects
// resolved, for the hooks: like the sandbox config they are the base's, so a
// candidate's spells widen nothing. Another build tool's base loaded no spell.
func (e *queueEnv) openInspector(ctx context.Context, verb string, targetGiven bool, inspector, target string) (types.BuildFacts, map[string]spell.Sandbox, func() error, error) { //nolint:ireturn // types.BuildFacts: *client.Workspace or the --inspector command
	if inspector != "" {
		if targetGiven {
			return nil, nil, nil, exit.Usagef("magus queue %s: --target has no effect with --inspector", verb)
		}
		cmd, err := queue.ParseCommand("--inspector", inspector)
		if err != nil {
			return nil, nil, nil, err
		}
		return queue.NewInspector(cmd, e.dir, queue.HookEnv{Sandbox: globalCfg.Sandbox}, queue.NewHookLog(e.stderr)), nil, func() error { return nil }, nil
	}
	ws, err := client.OpenWorkspace(ctx, e.dir, target)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("open the magus workspace at %s (pass --inspector for another build tool): %w", e.dir, err)
	}
	grants := ws.Sandboxes()
	return ws, grants, ws.Close, nil
}

func queueDescribe(ctx context.Context, e *queueEnv, args []string) error {
	f, _, fs, err := queueParse(e, "describe", "magus queue describe --provider <provider> --base <branch> [flags]", args, flags.BindQueueDescribe)
	if err != nil {
		return err
	}
	if err := queue.Required("describe", [2]string{"provider", f.Provider}, [2]string{"base", f.Base}); err != nil {
		return err
	}
	opts, err := output.Parse(global.output)
	if err != nil {
		return err
	}
	drv, cl, err := e.open(ctx, f.Remote, f.VCS)
	if err != nil {
		return err
	}
	remote, err := drv.RemoteURL(ctx, cl.Root, cl.Remote)
	if err != nil {
		return err
	}
	p, err := e.openProvider(ctx, f.Provider)
	if err != nil {
		return err
	}
	defer p.Close()
	// An empty --status-context asks for no setup, whose reads need permissions a pull
	// request job's token may lack.
	caps, err := p.Describe(ctx, types.ListQuery{Base: f.Base, RemoteURL: remote, StatusContext: f.StatusContext, App: f.App, SetupSteps: f.StatusContext != ""})
	var refused *types.SetupRefusedError
	if errors.As(err, &refused) {
		return fmt.Errorf("retry with %s: %w", queue.RenderRerun(e.root, fs, describeRerunFlags, refused.App), err)
	}
	if err != nil {
		return err
	}
	if opts.Format != outputText {
		var doc bytes.Buffer
		if err := queue.WriteCapabilities(&doc, f.Base, caps); err != nil {
			return err
		}
		return e.writeDocument(opts, doc.Bytes(), queue.CapabilitiesDoc{}, []string{f.Base})
	}
	if err := caps.Check(); err != nil {
		return fmt.Errorf("%s: %w", types.SchemaCapabilities, err)
	}
	return queue.WriteSetup(e.stdout, f.Provider, f.Base, caps)
}

func queueLs(ctx context.Context, e *queueEnv, args []string) error {
	f, _, _, err := queueParse(e, "ls", "magus queue ls --provider <provider> --base <branch> [flags]", args, flags.BindQueueLs)
	if err != nil {
		return err
	}
	if err := queue.Required("ls", [2]string{"provider", f.Provider}, [2]string{"base", f.Base}); err != nil {
		return err
	}
	opts, err := output.Parse(global.output)
	if err != nil {
		return err
	}
	drv, cl, err := e.open(ctx, f.Remote, f.VCS)
	if err != nil {
		return err
	}
	remote, err := drv.RemoteURL(ctx, cl.Root, cl.Remote)
	if err != nil {
		return err
	}
	p, err := e.openProvider(ctx, f.Provider)
	if err != nil {
		return err
	}
	defer p.Close()
	started := time.Now()
	changes, err := p.ListChanges(ctx, types.ListQuery{Base: f.Base, RemoteURL: remote})
	if err != nil {
		return err
	}
	fetch := jobstore.InflightFetch{
		Provider: f.Provider, Host: queue.RemoteHost(remote), Base: f.Base,
		At: started.Unix(), ElapsedMS: time.Since(started).Milliseconds(),
	}
	// One line, so a document on stdout is itself a JSONL record.
	var doc bytes.Buffer
	if err := queue.WriteChanges(&doc, changes); err != nil {
		return err
	}
	if opts.Format == outputText {
		_, err = e.stdout.Write(doc.Bytes())
	} else {
		names := make([]string, 0, len(changes.Changes)+len(changes.Unqueued))
		for _, c := range changes.Changes {
			names = append(names, c.ID)
		}
		for _, c := range changes.Unqueued {
			names = append(names, c.ID)
		}
		err = e.writeDocument(opts, doc.Bytes(), types.Changes{}, names)
	}
	if err != nil {
		return err
	}
	// Kept for every offline reader: ls jobs and magus\workspace().jobs().
	if err := queue.WriteSnapshot(cl.Root, queue.Snapshot{Fetched: fetch, Changes: changes}); err != nil {
		return fmt.Errorf("keep the snapshot: %w", err)
	}
	slog.InfoContext(ctx, fmt.Sprintf("read %d queued and %d other open changes from %s in %dms",
		len(changes.Changes), len(changes.Unqueued), orDash(fetch.Host), fetch.ElapsedMS), attr.Notice(""), attr.Component("queue"))
	return nil
}

func queuePlan(ctx context.Context, e *queueEnv, args []string) error {
	f, _, fs, err := queueParse(e, "plan", "magus queue plan --provider <provider> --out <file> [flags]", args, flags.BindQueuePlan)
	if err != nil {
		return err
	}
	if err := queue.Required("plan", [2]string{"out", f.Out}, [2]string{"provider", f.Provider}); err != nil {
		return err
	}
	if f.Depth < 1 || f.Parallel < 0 {
		return exit.Usagef("magus queue plan: --depth must be at least 1 and --parallel must not be negative")
	}
	in, err := queue.ReadChangesFile(e.path(f.Changes), e.stdin)
	if err != nil {
		return err
	}
	drv, cl, err := e.open(ctx, f.Remote, f.VCS)
	if err != nil {
		return err
	}
	p, err := e.openProvider(ctx, f.Provider)
	if err != nil {
		return err
	}
	defer p.Close()
	inspector, _, closeInspector, err := e.openInspector(ctx, "plan", flagGiven(fs, flags.FlagQueuePlanTarget), f.Inspector, f.Target)
	if err != nil {
		return err
	}
	defer func() { _ = closeInspector() }()
	planner, err := queue.NewPlanner(drv, cl, p, inspector)
	if err != nil {
		return err
	}
	if planner.CarryPolicy, err = e.carryPolicy(); err != nil {
		return err
	}
	planner.Depth, planner.Parallel, planner.Events, planner.Provider = f.Depth, f.Parallel, queue.NewEvents(e.stdout), f.Provider
	pl, err := planner.Run(ctx, in)
	if err != nil {
		return err
	}
	if err := writeQueueFile(e.path(f.Out), func(w io.Writer) error { return queue.WritePlan(w, pl) }); err != nil {
		return err
	}
	return queue.RecordPlan(cl.Root, pl)
}

func queueReviews(ctx context.Context, e *queueEnv, args []string) error {
	f, _, fs, err := queueParse(e, "reviews", "magus queue reviews --provider <provider> --base <branch> --change <id> [flags]", args, flags.BindQueueReviews)
	if err != nil {
		return err
	}
	if err := queue.Required("reviews", [2]string{"provider", f.Provider}, [2]string{"base", f.Base}, [2]string{"change", f.Change}); err != nil {
		return err
	}
	opts, err := output.Parse(global.output)
	if err != nil {
		return err
	}
	drv, cl, err := e.open(ctx, f.Remote, f.VCS)
	if err != nil {
		return err
	}
	remote, err := drv.RemoteURL(ctx, cl.Root, cl.Remote)
	if err != nil {
		return err
	}
	policy, err := e.carryPolicy()
	if err != nil {
		return err
	}
	p, err := e.openProvider(ctx, f.Provider)
	if err != nil {
		return err
	}
	defer p.Close()
	inspector, _, closeInspector, err := e.openInspector(ctx, "reviews", flagGiven(fs, flags.FlagQueueReviewsTarget), f.Inspector, f.Target)
	if err != nil {
		return err
	}
	defer func() { _ = closeInspector() }()
	report, err := queue.Reviews(ctx, drv, inspector, cl, p, queue.ReviewsQuery{
		Base: f.Base, RemoteURL: remote, Change: f.Change, Head: f.Head, Dismiss: f.Dismiss,
	}, policy)
	if err != nil {
		return err
	}
	if opts.Format != outputText {
		var doc bytes.Buffer
		if err := queue.WriteReviews(&doc, report); err != nil {
			return err
		}
		return e.writeDocument(opts, doc.Bytes(), types.ReviewReport{}, []string{f.Base})
	}
	return queue.WriteReviewLines(e.stdout, report)
}

// writeDocument renders one schema document the queue package encoded.
// Json and jsonl keep its bytes: a provider's workflow reads that one line.
// shape is the document's type, which a bare -o template lists, since a
// decoded document has lost its field types.
func (e *queueEnv) writeDocument(opts output.Options, doc []byte, shape any, names []string) error {
	switch opts.Format {
	case outputJSON, outputJSONL:
		_, err := e.stdout.Write(doc)
		return err
	case outputName:
		return emitNames(e.stdout, names)
	case outputTemplate:
		if opts.Template == "" {
			return writeFormatted(e.stdout, opts, shape)
		}
	case outputText, outputYAML:
	}
	var record map[string]any
	if err := codecjson.Unmarshal(doc, &record); err != nil {
		return err
	}
	return writeFormatted(e.stdout, opts, record)
}

func writeQueueFile(file string, write func(io.Writer) error) error {
	f, err := os.Create(file)
	if err != nil {
		return err
	}
	if err := write(f); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// queueScratch makes a scratch checkout directory for purpose, where candidates are
// checked out: under the checkout they would be discovered as a second copy of it.
func queueScratch(purpose string) (string, func(), error) {
	dir, err := xdg.ScratchCheckoutDir(purpose)
	if err != nil {
		return "", nil, err
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

// validateUnjudged is validate's exit status when it could not judge every change, as
// when a gate died by a signal. A failed candidate is 1 and a usage error 2.
const validateUnjudged = 3

func init() { //nolint:gochecknoinits // std cannot import cmd/magus's validation, which imports std
	std.QueueValidate = buzzQueueValidate
}

// queueValidation is one run of `magus queue validate`: the CLI's flags, or
// mergequeue\validate's plan and target with every other setting at its default.
type queueValidation struct {
	plan types.Plan
	// stdin, when set, holds the plan, read once every setting is checked.
	stdin io.Reader
	// argv is the gate: run in each candidate's box with the units appended.
	argv []string
	// target is the one the affected sets are computed for.
	target          string
	inspector       string
	targetGiven     bool
	remote, vcs     string
	only            string
	parallel        int
	env             string // comma-separated names passed to the gate's own magus
	remoteCacheRead bool
	regenerate      queue.Command
	// verdicts is the stream's file, made once every setting is checked; out, when
	// set, is the stream instead.
	verdicts string
	out      *queue.VerdictStream
	events   io.Writer
}

// queueValidate takes no --provider: it runs the changes' code, so it never talks to
// one.
func queueValidate(ctx context.Context, e *queueEnv, args []string) error {
	f, argv, fs, err := queueParse(e, "validate", "magus queue validate --stdin [flags] -- <command> [args...] < plan.json", args, flags.BindQueueValidate, "command...")
	if err != nil {
		return err
	}
	if !f.Stdin {
		return exit.Usagef("magus queue validate: --stdin is required; the plan is read from stdin (< plan.json)")
	}
	if f.Parallel < 0 {
		return exit.Usagef("magus queue validate: --parallel must not be negative")
	}
	var regenerate queue.Command
	if f.Regenerate != "" {
		if regenerate, err = queue.ParseCommand("--regenerate", f.Regenerate); err != nil {
			return err
		}
	}
	run := &queueValidation{stdin: e.stdin, argv: argv, target: f.Target, targetGiven: flagGiven(fs, flags.FlagQueueValidateTarget), inspector: f.Inspector,
		remote: f.Remote, vcs: f.VCS, only: f.Only, parallel: f.Parallel, env: f.Env, remoteCacheRead: f.RemoteCacheRead,
		regenerate: regenerate, events: e.stdout}
	if f.Verdicts != "" {
		run.verdicts = e.path(f.Verdicts)
	} else {
		// The verdicts own stdout; the events go beside the gates' output.
		run.out, run.events = queue.NewVerdictStream(e.stdout), e.stderr
	}
	sig, err := queue.Relayed(ctx, func(ctx context.Context) error { return run.run(ctx, e) })
	out := run.out
	if out == nil {
		// Refused before the stream was made.
		out = queue.NewVerdictStream(io.Discard)
	}
	err = errors.Join(err, out.Close())
	if sig != nil {
		queue.Reraise(sig)
		return magustypes.ExitError{Code: validateUnjudged, Err: fmt.Errorf("stopped by %v", sig)}
	}
	if err != nil {
		if exit.Code(err) == exit.Usage {
			return err
		}
		return magustypes.ExitError{Code: validateUnjudged, Err: err}
	}
	if failed := out.Failed(); failed > 0 {
		return magustypes.ExitError{Code: exit.Failure, Err: fmt.Errorf("%d of %d candidates failed `%s`", failed, len(out.Verdicts()), strings.Join(argv, " "))}
	}
	return nil
}

// run validates r.plan in the checkout e names, recording each verdict in r.out and
// ending it.
func (r *queueValidation) run(ctx context.Context, e *queueEnv) error {
	log := queue.NewHookLog(e.stderr)
	// The sandbox is the base's, like the trust set: a candidate's magus.yaml widens
	// neither.
	hookEnv := queue.HookEnv{Sandbox: globalCfg.Sandbox, CriticalFree: int64(globalCfg.Disk.CriticalFreeMB) << 20}
	var err error
	if r.remoteCacheRead {
		var proxy *queue.CacheReadProxy
		if proxy, hookEnv.Fixed, err = queueCacheRead(globalCfg.Cache.Remote, log); err != nil {
			return err
		}
		defer func() { _ = proxy.Close() }()
	}
	if r.stdin != nil {
		if r.plan, err = queue.ReadPlan(r.stdin); err != nil {
			return fmt.Errorf("stdin: %w", err)
		}
	}
	drv, cl, err := e.open(ctx, r.remote, r.vcs)
	if err != nil {
		return err
	}
	inspector, grants, closeInspector, err := e.openInspector(ctx, "validate", r.targetGiven, r.inspector, r.target)
	if err != nil {
		return err
	}
	defer func() { _ = closeInspector() }()
	hookEnv.Spells = grants
	if hookEnv, err = queue.PassEnv(hookEnv, r.env, "validate"); err != nil {
		return err
	}
	if r.out == nil {
		if r.out, err = queue.CreateVerdictStream(r.verdicts); err != nil {
			return err
		}
	}
	// Before any verdict, so apply following the directory can check each one.
	if err := r.out.WritePlan(r.plan); err != nil {
		return err
	}
	scratch, cleanup, err := queueScratch("merge-queue")
	if err != nil {
		return err
	}
	defer cleanup()
	gate := queue.CommandGate
	if r.only != "" {
		gate = queue.SingleCommandGate
	}
	v, err := queue.NewValidator(drv, cl, gate(r.argv, hookEnv, log), r.out, inspector, scratch)
	if err != nil {
		return err
	}
	v.Only, v.Parallel, v.Events = r.only, r.parallel, queue.NewEvents(r.events)
	if r.regenerate != nil {
		v.Regenerate = queue.CommandRegenerate(r.regenerate, hookEnv, log)
	}
	return v.Run(ctx, r.plan)
}

// buzzQueueValidate is mergequeue\validate: the run `magus queue validate --stdin <
// planFile -- magus run <target>` makes in dir, its verdicts returned rather than
// printed. target is resolved first, so a typo fails before any candidate is built.
func buzzQueueValidate(ctx context.Context, dir, planFile, target string) ([]magustypes.CandidateVerdict, error) {
	if err := resolveQueueTarget(ctx, dir, target); err != nil {
		return nil, err
	}
	pl, err := queue.ReadPlanFile(planFile)
	if err != nil {
		return nil, err
	}
	e := &queueEnv{dir: dir, stdin: strings.NewReader(""), stdout: io.Discard, stderr: os.Stderr}
	out := queue.NewVerdictStream(io.Discard)
	run := &queueValidation{plan: pl, argv: []string{"magus", "run", target}, target: target, out: out, events: io.Discard}
	err = run.run(ctx, e)
	verdicts := out.Verdicts()
	flat := make([]magustypes.CandidateVerdict, len(verdicts))
	for i, v := range verdicts {
		flat[i] = candidateVerdict(v)
	}
	return flat, err
}

// candidateVerdict is v as mergequeue\validate returns it, its change named by id.
func candidateVerdict(v types.Verdict) magustypes.CandidateVerdict {
	return magustypes.CandidateVerdict{Change: v.Change.ID, Head: v.Change.Head, BaseCommit: v.BaseCommit, CandidateCommit: v.CandidateCommit,
		Decision: v.Decision.String(), Code: string(v.Code), Reason: v.Reason, Argv: v.Argv, ExitCode: v.ExitCode, Result: string(v.Result)}
}

// resolveQueueTarget refuses target unless some project in the workspace at dir runs
// it: a spell's target, a magusfile's, or one a target policy names.
func resolveQueueTarget(ctx context.Context, dir, target string) (err error) {
	m, err := magus.Open(ctx, dir, cliOptions()...)
	if err != nil {
		return fmt.Errorf("open the magus workspace at %s: %w", dir, err)
	}
	defer func() { err = errors.Join(err, m.Close()) }()
	entries, err := m.ListTargets(ctx)
	if err != nil {
		return err
	}
	for _, t := range entries {
		if t.Name == target {
			return nil
		}
	}
	for _, p := range m.All() {
		if slices.Contains(p.MagusfileTargets, target) {
			return nil
		}
	}
	return magustypes.DiagnosticErrorf(magustypes.UnknownTarget, "no project in %s has target %q; run `magus describe targets` to list them", dir, target)
}

// queueCacheRead starts the proxy --remote-cache-read asks for and returns what every
// hook's environment takes to read through it. The runner's cache credentials are read
// here, in the process that runs no change's code, and reach no hook. A read is safe to
// hand a hook only because every entry replayed is verified, so the trust set is the
// base's, pinned for the hooks: a candidate's own magus.yaml cannot widen it or turn
// verification off.
func queueCacheRead(remote config.CacheRemote, log *queue.HookLog) (*queue.CacheReadProxy, []string, error) {
	upstream, token := os.Getenv("ACTIONS_RESULTS_URL"), secrets.New(os.Getenv("ACTIONS_RUNTIME_TOKEN"))
	switch {
	case upstream == "" || token.IsZero():
		return nil, nil, exit.Usagef("magus queue validate: --remote-cache-read reads through the runner's cache service, and ACTIONS_RESULTS_URL or ACTIONS_RUNTIME_TOKEN is not set; GitHub Actions gives them to an action, not a run: step, so export them to this step")
	case remote.Insecure:
		return nil, nil, exit.Usagef("magus queue validate: --remote-cache-read hands hooks only entries a trusted key signed, and cache.remote.insecure turns that check off")
	case len(remote.TrustedKeys) == 0:
		return nil, nil, exit.Usagef("magus queue validate: --remote-cache-read hands hooks only entries a trusted key signed, and cache.remote.trusted_keys names none")
	}
	proxy, err := queue.StartCacheReadProxy(upstream, token, log)
	if err != nil {
		return nil, nil, err
	}
	return proxy, append(proxy.Env(),
		"MAGUS_CACHE_REMOTE_TRUSTED_KEYS="+strings.Join(remote.TrustedKeys, ","),
		"MAGUS_CACHE_REMOTE_INSECURE=false",
		"MAGUS_CACHE_REMOTE_WRITE_ENABLED=false",
	), nil
}

// queueGate runs its command in a candidate box of HEAD through queue.GateCommit, the
// path validate's gate takes, with the sandbox and grants validate would give it, read
// by the same openInspector.
func queueGate(ctx context.Context, e *queueEnv, args []string) error {
	f, operands, _, err := queueParse(e, "gate", "magus queue gate [flags] -- <command> [args...]", args, flags.BindQueueGate, "command...")
	if err != nil {
		return err
	}
	var stdin string
	if f.StdinFile != "" {
		raw, err := os.ReadFile(e.path(f.StdinFile))
		if err != nil {
			return exit.Usagef("magus queue gate: --stdin-file: %v", err)
		}
		stdin = string(raw)
	}
	drv, _, err := e.open(ctx, f.Remote, f.VCS)
	if err != nil {
		return err
	}
	head, err := drv.FindCommit(ctx, e.dir, "HEAD")
	if err != nil {
		return err
	}
	_, grants, closeInspector, err := e.openInspector(ctx, "gate", false, "", "ci")
	if err != nil {
		return err
	}
	// Closed before the gate runs: the gate's magus may share this workspace's cache.
	if err := closeInspector(); err != nil {
		return err
	}
	env, err := queue.PassEnv(queue.HookEnv{Sandbox: globalCfg.Sandbox, Spells: grants, Cache: e.path(f.Cache)}, f.Env, "gate")
	if err != nil {
		return err
	}
	scratch, cleanup, err := queueScratch("merge-queue")
	if err != nil {
		return err
	}
	defer cleanup()
	err = queue.GateCommit(ctx, drv, e.dir, scratch, head.ID, operands, stdin, env, e.stdout, e.stderr)
	if why, code, ok := queue.HookFailed(err); ok {
		slog.ErrorContext(ctx, fmt.Sprintf("the gate on %s %s", head.Short, why), attr.Notice(""), attr.Component("magus queue gate"))
		return magustypes.ExitError{Code: code}
	}
	return err
}

func queueApply(ctx context.Context, e *queueEnv, args []string) error {
	f, operands, fs, err := queueParse(e, "apply", "magus queue apply --provider <provider> --base <branch> [flags] <source>", args, flags.BindQueueApply, "source")
	if err != nil {
		return err
	}
	if err := queue.Required("apply", [2]string{"provider", f.Provider}, [2]string{"base", f.Base}); err != nil {
		return err
	}
	switch {
	case f.Interval <= 0:
		return exit.Usagef("magus queue apply: --interval must be positive")
	case f.Once && flagGiven(fs, flags.FlagQueueApplyInterval):
		return exit.Usagef("magus queue apply: --interval has no effect with --once")
	}
	src, err := queue.ParseSource(operands[0])
	if err != nil {
		return exit.Usagef("magus queue apply: %v", err)
	}
	switch {
	case src.Run != "" && f.Workflow == "":
		return exit.Usagef("magus queue apply: a run: source needs --workflow, the definition the run must have run")
	case src.Dir != "" && f.Workflow != "":
		return exit.Usagef("magus queue apply: --workflow has no effect on a directory source")
	}
	who, err := queue.ParseCommitter(f.Committer)
	if err != nil {
		return exit.Usagef("magus queue apply: --committer: %v", err)
	}
	var regenerate queue.Command
	if f.Regenerate != "" {
		if regenerate, err = queue.ParseCommand("--regenerate", f.Regenerate); err != nil {
			return err
		}
	}
	p, err := e.openProvider(ctx, f.Provider)
	if err != nil {
		return err
	}
	defer p.Close()
	if src.Run != "" && !p.ListsArtifacts() {
		return fmt.Errorf("provider %q does not export list_artifacts, which reading run:%s needs", f.Provider, src.Run)
	}
	drv, cl, err := e.open(ctx, f.Remote, f.VCS)
	if err != nil {
		return err
	}
	remoteURL, err := drv.RemoteURL(ctx, cl.Root, cl.Remote)
	if err != nil {
		return err
	}
	inspector, grants, closeInspector, err := e.openInspector(ctx, "apply", flagGiven(fs, flags.FlagQueueApplyTarget), f.Inspector, f.Target)
	if err != nil {
		return err
	}
	defer func() { _ = closeInspector() }()
	events := queue.NewEvents(e.stdout)
	var from queue.PlanSource
	if src.Dir != "" {
		from = &queue.VerdictDir{Path: e.path(src.Dir), Follow: !f.Once, Interval: f.Interval}
	} else {
		// The unpacked run lives only as long as applying does.
		tmp, err := os.MkdirTemp("", "mergequeue-run-")
		if err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(tmp) }()
		from = &queue.ArtifactFollower{Lister: p, Source: src.Run, Path: tmp, Branch: f.Base, Definition: f.Workflow,
			ExpectedBase: os.Getenv("MERGEQUEUE_BASE_SHA"), Follow: !f.Once, Interval: f.Interval, Client: queueDownloads, Events: events}
	}
	pl, planned, err := from.Plan(ctx)
	if err != nil {
		return err
	}
	switch {
	case planned:
	case src.Dir != "":
		return fmt.Errorf("%s holds no %s", e.path(src.Dir), queue.PlanFile)
	case f.Once:
		events.Emit(queue.Event{Kind: queue.EventNotice, Reason: fmt.Sprintf("run %s has uploaded no plan yet; nothing to apply", src.Run)})
		return nil
	default:
		events.Emit(queue.Event{Kind: queue.EventNotice, Reason: fmt.Sprintf("run %s completed without a plan; nothing to apply", src.Run)})
		return nil
	}
	scratch, cleanup, err := queueScratch("merge-queue-apply")
	if err != nil {
		return err
	}
	defer cleanup()
	a, err := queue.NewApplier(drv, cl, p, from, inspector, scratch)
	if err != nil {
		return err
	}
	a.Base, a.RemoteURL = f.Base, remoteURL
	a.StatusContext, a.App, a.Interval, a.DryRun, a.Committer, a.Source, a.Events = f.StatusContext, f.App, f.Interval, globalCfg.DryRun, who, src.Run, events
	if a.CarryPolicy, err = e.carryPolicy(); err != nil {
		return err
	}
	if regenerate != nil {
		a.Regenerate = queue.CommandRegenerate(regenerate, queue.HookEnv{Sandbox: globalCfg.Sandbox, Spells: grants}, queue.NewHookLog(e.stderr))
	}
	return a.Run(ctx, pl)
}
