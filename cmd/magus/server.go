package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/egladman/magus/types/daemon"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/egladman/magus"
	"github.com/egladman/magus/broker"
	"github.com/egladman/magus/cmd/magus/gen/flags"
	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/changeset"
	"github.com/egladman/magus/internal/commands"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/httpx"
	"github.com/egladman/magus/internal/interp/bindings"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/maintenance"
	"github.com/egladman/magus/internal/observability"
	"github.com/egladman/magus/internal/proc"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/server"
	"github.com/egladman/magus/internal/service/console"
	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/libs/clikit/exit"
	"github.com/egladman/magus/libs/safetyscissors/budget"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/termkit"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/types/diff"
	"github.com/egladman/magus/vcs"
)

func serverCommand(ctx context.Context, root string, args []string) error {
	if len(args) == 0 {
		serverUsage()
		return exit.Usagef("magus server: target required (want one of %s)", strings.Join(childWords(commands.Server), ", "))
	}
	if args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		serverUsage()
		return nil
	}
	sub, rest := args[0], args[1:]
	if _, set := server.ForegroundFlag(args[:1]); set {
		// The process `server start` detaches: argv names what it is, and no `start` in
		// ps reads like a launcher that hung.
		return serverStart(ctx, args)
	}
	switch sub {
	case hint.ServerStart.Leaf():
		return serverStart(ctx, rest)
	case hint.ServerStop.Leaf():
		return serverStop(ctx, rest)
	case hint.ServerStatus.Leaf():
		return status(ctx, rest)
	case hint.ServerReload.Leaf():
		return serverReload(ctx, rest)
	case hint.ServerBroker.Leaf():
		return brokerCommand(ctx, rest)
	case jobs.NameRotateActivities:
		return serverRotateActivities(ctx, root, rest)
	case jobs.NameRotateLogs:
		return serverRotateLogs(ctx, root, rest)
	case jobs.NamePrunePreserved:
		return serverPrunePreserved(ctx, root, rest)
	case jobs.NameCheckReview:
		return serverCheckReview(ctx, root, rest)
	case jobs.NameCheckDrift:
		return serverCheckDrift(ctx, root, rest)
	default:
		return exit.Usagef("magus server: unknown target %q (want one of %s)", sub, strings.Join(childWords(commands.Server), ", "))
	}
}

func serverUsage() {
	page, _ := commandAt("server")
	fmt.Fprintf(os.Stderr, "usage: %s\n\n%s\n\nTargets:\n", page.Usage, page.Short)
	for _, c := range page.Visible().Children {
		fmt.Fprintf(os.Stderr, "  %-7s %s\n", c.Name, c.Short)
	}
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "The socket address is taken from --server-address, MAGUS_SERVER_ADDRESS,")
	fmt.Fprintln(os.Stderr, "or server.address in magus.yaml. When none is set, `server start` uses:")
	fmt.Fprintln(os.Stderr, "  "+proc.ServerDefaultAddr())
}

func serverStart(ctx context.Context, args []string) error {
	ctx = recorder.ContextWithEntryPoint(ctx, jobtypes.EntryPointServer)
	var sf *flags.ServerStartFlags
	_, err := commandParse("server start", args, func(fs *flag.FlagSet) {
		sf = flags.BindServerStart(fs)
		fs.Usage = func() {
			fmt.Fprintln(os.Stderr, "usage: magus server start [--foreground] [flags]")
			fmt.Fprintln(os.Stderr, "\nStart the server: MCP and the console over HTTP, the APIs, background jobs and")
			fmt.Fprintln(os.Stderr, "the warm graph and symbol watch. By default it auto-backgrounds: this command")
			fmt.Fprintln(os.Stderr, "detaches `magus server --foreground`, waits until it is accepting connections,")
			fmt.Fprintln(os.Stderr, "prints its pid, and returns 0. Starting when a server is already running is a")
			fmt.Fprintln(os.Stderr, "no-op that also returns 0.")
			fmt.Fprintln(os.Stderr, "\nWith --foreground the server runs in this process and blocks until stopped")
			fmt.Fprintf(os.Stderr, "(SIGINT / SIGTERM or `%s`), logging to stderr. Use it\n", hint.ServerStop.String())
			fmt.Fprintln(os.Stderr, "under a process supervisor (systemd --user) or when debugging.")
			fmt.Fprintln(os.Stderr, "\nSocket address: --server-address flag > MAGUS_SERVER_ADDRESS env >")
			fmt.Fprintf(os.Stderr, "server.address in magus.yaml > default (%s)\n", proc.ServerDefaultAddr())
			fmt.Fprintln(os.Stderr, "\nFlags (global flags also accepted):")
			printOwnDefaults(fs)
		}
	})
	if err != nil {
		return err
	}
	_ = sf.Foreground // the parent/child split is decided in server.StartBackground; here we always run the server

	addr := os.Getenv(proc.SocketEnv)
	if addr == "" {
		return fmt.Errorf("magus server: socket not available (no workspace found, or socket bind failed)")
	}
	slog.InfoContext(ctx, fmt.Sprintf("server (pid %d) listening on %s", os.Getpid(), addr), attr.Notice(""), attr.Component("magus"))

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	now := make(chan struct{})
	release := proc.Lifecycle{
		Hangup:  func() { reloadOnHangup(ctx) },
		Stop:    cancel,
		StopNow: func() { close(now) },
	}.Watch(ctx)
	defer release()
	startServerServices(ctx, cancel)

	// Block until a signal cancels ctx OR an RPC `server stop` closes the proc server. The
	// second case is the load-bearing one: the shutdown handler cancels only the listener's
	// own context (a sibling of this ctx), so without observing srv.Done() the server would
	// keep running after its socket was already torn down.
	var serverDone <-chan struct{}
	if serverHost != nil {
		serverDone = serverHost.Done()
	}
	select {
	case <-ctx.Done():
	case <-serverDone:
	case <-now:
		return nil
	}
	return awaitServerStop(ctx, globalCfg.ShutdownGrace, now)
}

// awaitServerStop cancels the runs the server adopted and waits for them to unwind, for
// at most grace or until now closes. Past either the process exits with them still
// unwinding, which ends them anyway: they are goroutines in this process.
func awaitServerStop(ctx context.Context, grace time.Duration, now <-chan struct{}) error {
	if serverHost == nil {
		return nil
	}
	serverHost.Stop()
	stopped := serverHost.Stopped()
	if stopped == nil {
		return nil
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-stopped:
	case <-now:
	case <-timer.C:
		slog.With(attr.Component("server")).WarnContext(ctx, "the runs it adopted did not unwind within shutdown_grace; exiting anyway",
			slog.Duration("grace", grace))
	}
	return nil
}

// reloadOnHangup answers SIGHUP the way `magus server reload` is answered: drop the open
// workspaces so the next command against each reads magus.yaml as it now stands.
func reloadOnHangup(ctx context.Context) {
	if serverHost == nil {
		return
	}
	dropped, busy := serverHost.Reload()
	slog.With(attr.Component("server")).InfoContext(ctx, "reloaded configuration on SIGHUP; a busy workspace keeps the config it started with",
		slog.Int("dropped", dropped), slog.Int("busy", busy))
}

// startServerServices opens what the server serves beyond its socket: the VCS hooks that
// poke it, the graph and symbol watch, MCP and the console over HTTP on mcp.address, and
// the maintenance scheduler. A var so a test can observe it without binding a port.
var startServerServices = func(ctx context.Context, cancel context.CancelFunc) {
	// The socket is unusable by a person and the console is the thing they open, so it is
	// printed here rather than left in the log. A console that is not mounted says so: a
	// silent absence is what sends somebody reading the server's source.
	if u := consoleRootURL(); u != "" {
		slog.InfoContext(ctx, fmt.Sprintf("console at %s (it asks for a token; `%s` mints one)", u, hint.ConfigConsoleTokenCreate.With("--expires", console.LinkTokenExpires())), attr.Notice(""), attr.Component("magus"))
	} else {
		slog.InfoContext(ctx, "no console is mounted (none is built, or console.enabled is false)", attr.Notice(""), attr.Component("magus"))
	}
	slog.InfoContext(ctx, fmt.Sprintf("send SIGINT / SIGTERM or run `%s` to shut down; SIGHUP reloads configuration", hint.ServerStop), attr.Notice(""), attr.Component("magus"))

	server.RefreshVCSHooks(ctx)

	// The host's provider was built by startServer (which runs before this command handler)
	// so the bridge Magus shares the same OTel instruments the per-workspace builds record
	// into.
	serverHost.StartBridge(ctx, cancel)

	// Socket and the activity base are set later in startup, so the
	// scheduler reads them per tick.
	maintenance.Start(ctx, maintenance.Options{
		Schedule: globalCfg.Server.Maintenance,
		Socket:   func() string { return os.Getenv(proc.SocketEnv) },
		Activity: serverHost.ActivityLocation,
		Version:  version,
	})
}

// consoleReadyTimeout bounds the wait for a freshly spawned server to serve the console.
// It covers process start, socket bind, and bridge mount together, so it is longer than
// the socket alone would need.
const consoleReadyTimeout = 20 * time.Second

// ensureConsoleServer brings the server up when a command needs the console.
//
// The console IS the server's own front end, so `graph export --follow` is a plain request
// for a server and starting one is doing what was asked rather than a side effect.
// Commands that merely run FASTER with a server never call this, which is why an ordinary
// build (and therefore CI) never starts one.
//
// A server already up whose console is not serving is NOT restarted: a second one cannot
// fix a bridge disabled by config or bound elsewhere, and it would leave two running where
// the user asked for none.
//
// root names the workspace the child will serve. One socket per user serves every
// workspace, so a server started from here is authoritative for whoever connects next;
// saying which tree it came up in is what stops it reading as "the server", the same
// reason servingSuffix exists on the `server start` path.
func ensureConsoleServer(ctx context.Context, addr, root string) error {
	probe := func() error {
		pctx, cancel := context.WithTimeout(ctx, httpx.ProbeLiveBridgeTimeout)
		defer cancel()
		return httpx.ProbeLiveBridge(pctx, addr)
	}
	if err := probe(); err == nil {
		return nil
	}
	if sock := resolveServerAddr(""); proc.SocketLive(ctx, sock) {
		return fmt.Errorf("the server is running on %s but its console is not serving at %s, check console.enabled and mcp.address", sock, addr)
	}

	slog.InfoContext(ctx, fmt.Sprintf("starting the server to serve the console, from %s.", root), attr.Notice(""), attr.Component("magus"))
	logPath := server.LogPath()
	pid, err := proc.SpawnDetached([]string{"server", "--foreground"}, logPath)
	if err != nil {
		return fmt.Errorf("could not start the server: %w", err)
	}
	// A serving console proves the socket bound AND the bridge mounted, so waiting on the
	// socket first would add a failure mode without adding information.
	deadline := time.Now().Add(consoleReadyTimeout)
	for {
		if err := probe(); err == nil {
			slog.InfoContext(ctx, fmt.Sprintf("server started (pid %d); logs at %s; `%s` stops it", pid, logPath, hint.ServerStop), attr.Notice(""), attr.Component("magus"))
			return nil
		}
		if time.Now().After(deadline) {
			server.ReapSpawned(ctx, pid, "")
			return fmt.Errorf("server (pid %d) did not serve the console at %s within %s, see %s", pid, addr, consoleReadyTimeout, logPath)
		}
		select {
		case <-ctx.Done():
			server.ReapSpawned(ctx, pid, "")
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// reportDeadSeats names each validation seat a dead group holds. A pool sweep cannot free
// one: the broker it lives in is the same build, and a seat outlives the run that took it
// while any process keeps its connection open. It says so rather than freeing the seat,
// because only `magus job stop` proves the groups it would release are the recorded ones.
func reportDeadSeats(ctx context.Context) {
	work, err := queryWork(ctx)
	if errors.Is(err, broker.ErrUnavailable) {
		return
	}
	if err != nil {
		slog.WarnContext(ctx, "could not read the broker's validation seats, so dead ones go unreported", attr.Notice(""), attr.Component("magus"), attr.Error(err))
		return
	}
	for _, seat := range work.Seats {
		if seat.Dead() {
			slog.WarnContext(ctx, server.DeadSeatText(seat), attr.Notice(""), attr.Component("magus"))
		}
	}
}

// serverStop shuts down the persistent server, or with --pools the live
// per-process pool parents whose build differs from this binary.
func serverStop(ctx context.Context, args []string) error {
	var tf *flags.ServerStopFlags
	_, err := commandParse("server stop", args, func(fs *flag.FlagSet) {
		tf = flags.BindServerStop(fs)
		fs.Usage = func() {
			fmt.Fprintln(os.Stderr, "usage: magus server stop [flags]")
			fmt.Fprintln(os.Stderr, "\nSend a graceful shutdown request to the running server. In-flight RPCs")
			fmt.Fprintln(os.Stderr, "complete before the server exits. The broker is a separate process; the")
			fmt.Fprintf(os.Stderr, "services it hosts are stopped with `%s`.\n", hint.BrokerStop.With("--services"))
			fmt.Fprintln(os.Stderr, "\nFlags (global flags also accepted):")
			printOwnDefaults(fs)
		}
	})
	if err != nil {
		return err
	}
	opts, err := outputOptionsOrDefault()
	if err != nil {
		return err
	}
	if tf.Pools {
		if opts.Format != outputText {
			return exit.Usagef("magus server stop --pools: -o is not supported")
		}
		err := proc.StopStalePools(ctx, version)
		reportDeadSeats(ctx)
		return err
	}

	// Confirm a server is actually there before claiming to stop it, and capture its pid
	// for the report. A resolved address does not guarantee a live one (a configured
	// server.address, or a stale socket), so a failed status query means nothing to stop.
	addr := resolveServerAddr(tf.Socket)
	st, qerr := proc.QueryStatus(ctx, addr)
	if proc.ServerOutdated(qerr) {
		return qerr
	}
	if qerr != nil {
		if opts.Format != outputText {
			if err := emitRecord(opts, serverStopOutput{Address: addr}, []string{}); err != nil {
				return err
			}
			return exit.Reported(exit.Failure)
		}
		slog.ErrorContext(ctx, "no server is running at "+addr, attr.Notice(""), attr.Component("magus"))
		return exit.Reported(exit.Failure)
	}
	if err := proc.Shutdown(ctx, addr); err != nil {
		return fmt.Errorf("server stop: %w", err)
	}
	// Verify the server is actually gone rather than trusting the shutdown reply. The
	// shutdown handler acknowledges before the process has torn down, and an earlier bug made
	// stop a silent no-op, so stop must observe the socket stop answering before reporting.
	if err := proc.WaitSocketGone(ctx, addr, proc.StopTimeout); err != nil {
		return fmt.Errorf("server stop: server (pid %d) on %s did not stop within %s", st.ParentPID, addr, proc.StopTimeout)
	}
	if opts.Format != outputText {
		return emitRecord(opts, serverStopOutput{Stopped: true, PID: st.ParentPID, Address: addr}, []string{addr})
	}
	if st.ParentPID != 0 {
		slog.InfoContext(ctx, fmt.Sprintf("stopped server (pid %d)", st.ParentPID), attr.Notice(""), attr.Component("magus"))
	} else {
		slog.InfoContext(ctx, "stopped server", attr.Notice(""), attr.Component("magus"))
	}
	return nil
}

type serverStopOutput struct {
	Stopped bool   `json:"stopped"`
	PID     int    `json:"pid"`
	Address string `json:"address"`
}

type serverReloadOutput struct {
	Running bool `json:"running"`
	Dropped int  `json:"dropped"`
	Busy    int  `json:"busy"`
}

type serverRotateOutput struct {
	Removed    int   `json:"removed"`
	FreedBytes int64 `json:"freed_bytes"`
}

type serverPrunePreservedOutput struct {
	VCS     string   `json:"vcs"`
	Dropped []string `json:"dropped"`
}

type serverRotateActivitiesOutput struct {
	CacheDir string `json:"cache_dir"`
}

// resolveServerAddr is where the server listens: an explicit --socket, then
// server.address (the flag, env and yaml all land there), then server.sock. It never
// consults MAGUS_PROC_SOCKET or scans the socket directory, which could only find a
// per-process pool that dies with its command, and never the server.
func resolveServerAddr(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if v := globalCfg.Server.Address; v != "" {
		return v
	}
	return proc.ServerDefaultAddr()
}

// jobRunCatalog submits one of the server's OWN jobs and returns immediately, the CLI
// counterpart to the magus.job.v1alpha1 JobService RPC. The set is the shared jobs registry
// (sync-graph, rotate-activities, rotate-logs, clear-cache); `job run` with no name lists
// them. With no server running it submits nothing, so the VCS refresh hook (which calls
// `job run sync-graph`) never blocks or fails a checkout; for sync-graph it records that
// outcome, like every other, for a later not-indexed verdict to name. The server coalesces an identical
// in-flight job, reported back as an empty invocation id ("already running").
//
// It dials the server's own socket and nothing else: only the server runs a job that
// outlives this process, and no per-process pool ever binds that socket.
//
// RUN rather than fork, and the difference is the user's: fork declares work somebody else
// will hold, and nobody forks the server's housekeeping. `run` is the shell's word for
// starting something you do not hold, which is exactly what submitting this is.
func jobRunCatalog(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		jobRunUsage()
		return nil
	}
	args, err := commandParse("job run", args, nil)
	if err != nil {
		return err
	}
	opts, err := outputOptionsOrDefault()
	if err != nil {
		return err
	}
	if len(args) == 0 {
		jobRunUsage()
		return nil
	}
	name := args[0]
	entry, ok := jobs.Lookup(name)
	if !ok {
		return fmt.Errorf("magus job run: no job named %q, run `%s` to list them", name, hint.JobRun)
	}
	addr := resolveServerAddr("")
	report := func(rec jobRunOutput) error {
		if opts.Format == outputText {
			return nil
		}
		rec.Job = name
		return emitRecord(opts, rec, []string{name})
	}
	if !proc.SocketLive(ctx, addr) {
		recordSyncRequest(ctx, name, maintenance.SyncRequest{Outcome: maintenance.SyncNoServer})
		return report(jobRunOutput{Outcome: "no-server"}) // no server: quietly do nothing so a checkout hook is never delayed
	}
	argv := entry.Argv
	if name == jobs.NameCheckDrift {
		argv = changeset.CheckDriftJobArgv(args[1:], hookStdin())
	}
	inv, err := proc.SubmitJob(ctx, addr, argv, version)
	if err != nil {
		// Best-effort: a hook must not fail a checkout. Swallow and succeed; the next
		// trigger (hook, RPC, or manual submit) will catch up.
		slog.With(attr.Component("server job")).DebugContext(ctx, "submit failed", slog.String("job", name), attr.Error(err))
		recordSyncRequest(ctx, name, maintenance.SyncRequest{Outcome: maintenance.SyncRefused, Detail: err.Error()})
		return report(jobRunOutput{Outcome: "refused", Detail: err.Error()})
	}
	if inv == "" { // the server coalesced this into an already-running job of the same kind
		recordSyncRequest(ctx, name, maintenance.SyncRequest{Outcome: maintenance.SyncCoalesced})
		slog.InfoContext(ctx, name+" is already running", attr.Notice(""), attr.Component("magus"))
	} else {
		recordSyncRequest(ctx, name, maintenance.SyncRequest{Outcome: maintenance.SyncSubmitted, Job: inv})
		slog.InfoContext(ctx, fmt.Sprintf("submitted %s in the background (job %s)", name, inv), attr.Notice(""), attr.Component("magus"))
	}
	if opts.Format != outputText {
		outcome := "submitted"
		if inv == "" {
			outcome = "coalesced"
		}
		return report(jobRunOutput{Outcome: outcome, Invocation: inv})
	}
	printJobWatchHint(ctx)
	return nil
}

type jobRunOutput struct {
	Job        string `json:"job"`
	Outcome    string `json:"outcome"`
	Invocation string `json:"invocation,omitempty"`
	Detail     string `json:"detail,omitempty"`
}

// recordSyncRequest leaves what a sync-graph submit did where a later not-indexed verdict
// reads it (see indexCause). The VCS refresh hook discards this command's output, and
// without the record a hook that ran with no server looks the same as one that never ran.
// One small file write, so the hook stays fast; a failure is logged and never fails it.
func recordSyncRequest(ctx context.Context, name string, r maintenance.SyncRequest) {
	if name != jobs.NameSyncGraph {
		return
	}
	root := resolveRootOrEmpty("")
	if root == "" {
		return
	}
	dir, err := knowledgeStoreDir(root)
	if err == nil {
		r.At = time.Now()
		err = maintenance.RecordSyncRequest(dir, r)
	}
	if err != nil {
		slog.With(attr.Component("server job")).DebugContext(ctx, "sync request not recorded", attr.Error(err))
	}
}

// printJobWatchHint prints a link to watch jobs in the console dashboard.
//
// The link is UNAUTHENTICATED and the token stays one shell substitution away, which is the
// same call liveExplorerLink already made and for the same reason. A fragment is never
// transmitted on the document GET, so embedding the token read as safe. But the line is
// still a credential written to stdout, and stdout is scrollback, a captured run log, a
// termcast, and the context of whatever agent ran the command. This repository has already
// rotated tokens that escaped that way.
//
// The terminal check stays, but it is no longer a secrecy measure: it is that this line
// invites somebody to go look at something, and the VCS refresh hook is not somebody. A
// suggestion nobody can act on is noise in a log.
func printJobWatchHint(ctx context.Context) {
	if !termkit.IsTerminalWriter(os.Stderr, termkit.SystemProbe) {
		return
	}
	if u := consoleWatchURL(); u != "" {
		slog.LogAttrs(ctx, slog.LevelInfo, "watch it in the console dashboard: "+u,
			attr.Notice(""), attr.Component("magus"), attr.Next(console.OpenCommand(u)))
	}
}

// consoleWatchURL builds the console dashboard URL for watching jobs, served BY this
// server from its own loopback origin (http://<host>/console/dashboard/): the browser
// loads the page and connects back to this server over that one loopback origin and shows
// the running pool, where a submitted job appears and deep-links to its live log. Returns
// "" when the console is disabled.
//
// It NEVER embeds the bearer token (see printJobWatchHint), so it also no longer depends on
// a token being loadable. It used to return "" when auth.Load failed, which meant a reader
// with no token yet was shown nothing at all rather than the URL plus the command that mints
// one.
func consoleWatchURL() string {
	if globalCfg.Console.Enabled != nil && !*globalCfg.Console.Enabled {
		return ""
	}
	return console.Link(console.LinkOpts{Host: mcpAddrString(), App: "dashboard"})
}

// consoleRootURL is the console's own address, for the three places a person is already
// looking when they need it: `server start`, `status`, and `session --brief`. Empty when
// the console is disabled or there is no address to build one from.
//
// It exists because the address was only ever in the server's log, on a line written for a
// machine ("static console mounted path=/console/"), so the one page built for a person
// to look at was the one nothing told them how to reach.
func consoleRootURL() string {
	if globalCfg.Console.Enabled != nil && !*globalCfg.Console.Enabled {
		return ""
	}
	return console.Root(mcpAddrString())
}

// consoleDiffURL builds the console Diff app URL for the working changeset, with the same
// degrade as consoleWatchURL: "" when the console is disabled, and never a token in the link.
func consoleDiffURL() string {
	if globalCfg.Console.Enabled != nil && !*globalCfg.Console.Enabled {
		return ""
	}
	return console.Link(console.LinkOpts{Host: mcpAddrString(), App: "diff"})
}

func jobRunUsage() {
	fmt.Fprintln(os.Stderr, "usage: magus job run <name>")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "Submit one of the server's own jobs, the housekeeping magus does for itself,")
	fmt.Fprintln(os.Stderr, "then return immediately. It shows beside every other job in `magus ls jobs`.")
	fmt.Fprintln(os.Stderr, "A no-op when no server is running, so a VCS hook can call it unconditionally.")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "check-drift takes the name of the git hook that runs it, then that hook's own")
	fmt.Fprintln(os.Stderr, "arguments; for pre-push it reads the refs being pushed from standard input.")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "Jobs:")
	for _, j := range jobs.All() {
		fmt.Fprintf(os.Stderr, "  %-16s%s\n", j.Name, j.Desc)
	}
}

// serverRotateActivities is the worker for the rotate-activities job: it trims the workspace
// activity trail back to its cap and garbage-collects orphaned payload blobs. It runs inside the
// server when dispatched as a job (reusing the warm workspace) and works standalone with no
// server too. The trail lives under the workspace cache dir, the same base the MCP handler
// writes and the ActivityService reads. Normally reached via `magus job run rotate-activities`.
func serverRotateActivities(ctx context.Context, root string, args []string) error {
	if _, err := commandParse("server rotate-activities", args, func(fs *flag.FlagSet) {
		fs.Usage = func() {
			fmt.Fprintln(os.Stderr, "usage: magus server rotate-activities")
			fmt.Fprintln(os.Stderr, "")
			fmt.Fprintln(os.Stderr, "Trim the activity trail to its cap and drop orphaned payload blobs. This is")
			fmt.Fprintf(os.Stderr, "the worker for `%s`; prefer that form.\n", hint.JobRun.With("rotate-activities"))
		}
	}); err != nil {
		return err
	}
	opts, err := outputOptionsOrDefault()
	if err != nil {
		return err
	}
	m, err := loadMagus(ctx, root)
	if err != nil {
		return fmt.Errorf("server rotate-activities: %w", err)
	}
	if err := recorder.RotateCalls(ctx, m.CacheDir()); err != nil {
		return fmt.Errorf("server rotate-activities: %w", err)
	}
	if opts.Format != outputText {
		return emitRecord(opts, serverRotateActivitiesOutput{CacheDir: m.CacheDir()}, []string{m.CacheDir()})
	}
	return nil
}

// serverRotateLogs is the worker for the rotate-logs job: it trims the invocation run-log
// journals (<cacheDir>/runs/<inv>.jsonl) to the count and byte caps and drops anything older
// than config.Maintenance.RotateLogs, keeping the most recent ones. It runs inside the server
// when dispatched as a job and works standalone too. Normally reached via
// `magus job run rotate-logs`.
func serverRotateLogs(ctx context.Context, root string, args []string) error {
	if _, err := commandParse("server rotate-logs", args, func(fs *flag.FlagSet) {
		fs.Usage = func() {
			fmt.Fprintln(os.Stderr, "usage: magus server rotate-logs")
			fmt.Fprintln(os.Stderr, "")
			fmt.Fprintln(os.Stderr, "Trim the invocation run-log journals to their cap, keeping the most recent.")
			fmt.Fprintf(os.Stderr, "This is the worker for `%s`; prefer that form.\n", hint.JobRun.With("rotate-logs"))
		}
	}); err != nil {
		return err
	}
	opts, err := outputOptionsOrDefault()
	if err != nil {
		return err
	}
	m, err := loadMagus(ctx, root)
	if err != nil {
		return fmt.Errorf("server rotate-logs: %w", err)
	}
	removed, freed := cache.NewOutputStore(m.CacheDir()).RotateRuns(cache.DefaultMaxRuns, cache.DefaultMaxRunBytes, globalCfg.Server.Maintenance.RotateLogs)
	slog.InfoContext(ctx, "rotated run-logs", slog.Int("removed", removed), slog.Int64("bytes_freed", freed))
	if opts.Format != outputText {
		return emitRecord(opts, serverRotateOutput{Removed: removed, FreedBytes: freed}, []string{m.CacheDir()})
	}
	return nil
}

// serverPrunePreserved is the worker for the prune-preserved job: it drops the working-copy
// captures `vcs checkpoint --preserve` minted once they outlive the retention that flag
// promises. It runs inside the server when dispatched as a job and works standalone too.
// Normally reached via `magus job run prune-preserved`.
//
// The failure is RETURNED here, where Preserve's own prune deliberately discards it. The
// two are not the same call: a housekeeping failure reported out of Preserve would send a
// caller looking for work that is safely stored, while a pass whose only job IS the
// housekeeping has nothing else to report, and a store nobody can prune any more has to be
// visible somewhere. Here that is the job's outcome in the activity trail.
func serverPrunePreserved(ctx context.Context, root string, args []string) error {
	if _, err := commandParse("server "+jobs.NamePrunePreserved, args, func(fs *flag.FlagSet) {
		fs.Usage = func() {
			fmt.Fprintln(os.Stderr, "usage: magus server prune-preserved")
			fmt.Fprintln(os.Stderr, "")
			fmt.Fprintln(os.Stderr, "Drop the working-copy captures `magus vcs checkpoint --preserve` minted")
			fmt.Fprintln(os.Stderr, "once they are past their retention. Sapling captures survive this pass;")
			fmt.Fprintln(os.Stderr, "Jujutsu mints none. This is the worker for")
			fmt.Fprintf(os.Stderr, "`%s`; prefer that form.\n", hint.JobRun.With(jobs.NamePrunePreserved))
		}
	}); err != nil {
		return err
	}
	opts, err := outputOptionsOrDefault()
	if err != nil {
		return err
	}
	m, err := loadMagus(ctx, root)
	if err != nil {
		return fmt.Errorf("server %s: %w", jobs.NamePrunePreserved, err)
	}
	res, err := vcs.Resolve(ctx, m.Root(), "", m.VCSOptions())
	if err != nil {
		return fmt.Errorf("server %s: %w", jobs.NamePrunePreserved, err)
	}
	dropped, err := vcs.PrunePreserved(ctx, m.Root(), res)
	switch {
	case errors.Is(err, types.ErrVCSUnsupported):
		// A backend with no captures to drop is a notice, not a failure.
		noticeUnsupportedPrune(ctx, res.Name, err)
		dropped = nil
	case err != nil:
		return fmt.Errorf("server %s: %w", jobs.NamePrunePreserved, err)
	default:
		slog.InfoContext(ctx, "pruned preserved captures",
			slog.Int("dropped", len(dropped)), slog.String("vcs", res.Name))
	}
	if opts.Format != outputText {
		names := append(make([]string, 0, len(dropped)), dropped...)
		return emitRecord(opts, serverPrunePreservedOutput{VCS: res.Name, Dropped: names}, names)
	}
	return nil
}

// noticeUnsupportedPrune says, once per run, that the backend keeps no captures the
// prune can drop, and why. It is a notice, not an error: nothing is left unpruned that
// this backend could have pruned.
func noticeUnsupportedPrune(ctx context.Context, vcsName string, err error) {
	slog.InfoContext(ctx, fmt.Sprintf("prune-preserved skipped: %s has no preserved captures to drop", vcsName),
		attr.Error(err), attr.Notice(""), attr.Component("magus"))
}

// serverReload drops the workspaces a running server holds open, so the next command
// against each reopens it and re-reads its config.
//
// It exists because editing magus.yaml otherwise meant restarting the server: the server
// keeps a workspace warm across invocations, and each one captured its config when it
// loaded. Nothing was stale in a way that looked broken: the setting had no
// effect until something evicted the workspace, which is a TTL away and invisible.
//
// Deliberately not a `server job`: a job is dispatched against a workspace, so it would
// acquire the very entry it is meant to drop and then have to exempt itself. This is a
// control operation on the server, like `stop`, and sits beside it.
func serverReload(ctx context.Context, args []string) error {
	var socket string
	_, err := commandParse("server reload", args, func(fs *flag.FlagSet) {
		fs.StringVar(&socket, "socket", "", "Server socket (default: config / MAGUS_SERVER_ADDRESS / server.sock)")
		fs.Usage = func() {
			fmt.Fprintln(os.Stderr, "usage: magus server reload [flags]")
			fmt.Fprintln(os.Stderr, "\nRe-read configuration without restarting the server. Drops the workspaces")
			fmt.Fprintln(os.Stderr, "the server is holding open, so the next command against each reopens it and")
			fmt.Fprintln(os.Stderr, "picks up magus.yaml as it now stands.")
			fmt.Fprintln(os.Stderr, "\nA workspace with a run in flight is left alone: it keeps the config it")
			fmt.Fprintln(os.Stderr, "started with, and is reported so you know to re-run this once it finishes.")
			fmt.Fprintln(os.Stderr, "\nFlags (global flags also accepted):")
			printOwnDefaults(fs)
		}
	})
	if err != nil {
		return err
	}
	opts, err := outputOptionsOrDefault()
	if err != nil {
		return err
	}

	// No server means nothing is holding a stale config: every one-shot command reads
	// magus.yaml as it runs. Saying so and exiting 0 is the honest answer: this is "make
	// sure nothing is holding an old config", and nothing is.
	addr := resolveServerAddr(socket)
	if _, qerr := proc.QueryStatus(ctx, addr); qerr != nil {
		if proc.ServerOutdated(qerr) {
			return qerr
		}
		if opts.Format != outputText {
			return emitRecord(opts, serverReloadOutput{}, []string{addr})
		}
		slog.InfoContext(ctx, "no server is running; every command already reads the current config", attr.Notice(""), attr.Component("magus"))
		return nil
	}

	dropped, busy, err := proc.ReloadConfig(ctx, addr)
	if err != nil {
		return fmt.Errorf("server reload: %w", err)
	}
	if opts.Format != outputText {
		return emitRecord(opts, serverReloadOutput{Running: true, Dropped: dropped, Busy: busy}, []string{addr})
	}
	switch {
	case dropped == 0 && busy == 0:
		slog.InfoContext(ctx, "the server held no open workspaces; the next command reads the current config", attr.Notice(""), attr.Component("magus"))
	case busy > 0:
		slog.InfoContext(ctx, fmt.Sprintf("reloaded %d workspace(s); %d still running and kept the config they started with, so re-run this when they finish", dropped, busy), attr.Notice(""), attr.Component("magus"))
	default:
		slog.InfoContext(ctx, fmt.Sprintf("reloaded %d workspace(s); the next command against each reads the current config", dropped), attr.Notice(""), attr.Component("magus"))
	}
	return nil
}

// serverCheckReview is the worker for the check-review job: it notes, once, that a review this
// tree took part in has merged, so the conversation can be kept before it becomes only a page on
// somebody else's website.
//
// A JOB rather than a poll in the browser, because the console is optional and a merge does not
// wait for it to be open. Being a job also buys what a hand-rolled timer had to fake: coalescing,
// a configured interval, a last-run the schedule reads back from the trail so it survives a
// restart, and idle-gating so it never competes with a build.
//
// The gate is the SESSION, and it is what keeps this from being a tracker: no review session for
// this tree means the reader never opened a review here, and no forge is asked anything at all.
// Opening a review is the opt-in.
//
// A merge that lands while the reader has marked the review as being read is reported even when
// nothing was said on it, and is counted with the time the reader had been at it; see
// [changeset.ReadingMark]. A mark stops counting after [changeset.ReadingTTL] and is cleared when
// its review closes unmerged, so a forgotten mark does not keep the forge being asked.
//
// It records rather than notifies. The event is the durable fact; the console's watcher reads the
// trail for it, exactly as it already does for a share being opened. Normally reached via
// `magus job run check-review`.
func serverCheckReview(ctx context.Context, root string, args []string) error {
	if _, err := commandParse("server "+jobs.NameCheckReview, args, func(fs *flag.FlagSet) {
		fs.Usage = func() {
			fmt.Fprintln(os.Stderr, "usage: magus server check-review")
			fmt.Fprintln(os.Stderr, "")
			fmt.Fprintln(os.Stderr, "Note when a review this tree took part in has merged. This is the worker")
			fmt.Fprintf(os.Stderr, "for `%s`; prefer that form.\n", hint.JobRun.With("check-review"))
		}
	}); err != nil {
		return err
	}
	m, err := loadMagus(ctx, root)
	if err != nil {
		return fmt.Errorf("server %s: %w", jobs.NameCheckReview, err)
	}
	// The PERSISTED watermark, not a session. This runs in its own process, so the store's
	// in-memory session map is empty by construction: reading it was a gate that could never
	// open, and the job was a guaranteed no-op until this was fixed.
	store := changeset.NewStore(m.CacheDir())
	seen, err := store.LoadSeenComments()
	if err != nil {
		return fmt.Errorf("server %s: %w", jobs.NameCheckReview, err)
	}
	drafts, err := store.LoadDrafts()
	if err != nil {
		return fmt.Errorf("server %s: %w", jobs.NameCheckReview, err)
	}
	reading, err := store.LoadReading()
	if err != nil {
		return fmt.Errorf("server %s: %w", jobs.NameCheckReview, err)
	}
	if reading.Expired(time.Now()) {
		// A forgotten tab is not a reader. Ignored from here on, and cleared so the gate below
		// stops treating it as the reason to ask the forge.
		dropReading(ctx, store, reading)
		reading = changeset.ReadingMark{}
	}
	if len(seen) == 0 && len(drafts) == 0 && !reading.Active() {
		// Nothing persisted means nobody has read or drafted anything in a review here, which is
		// the opt-in: no forge is asked about a workspace whose reviews were never opened. Saying
		// "I am reading this now" is opening one.
		return nil
	}
	from := m.ReviewOrigin(ctx)
	at := bindings.FindReview(ctx, from.Branch, from.Remote)
	if !at.Open() {
		return nil
	}
	if at.Closed() && reading.Matches(at) {
		// Closed without merging: nobody will be hurt by a merge that is not coming.
		dropReading(ctx, store, reading)
		reading = changeset.ReadingMark{}
	}
	// Reachability is READ here, unlike in the views that render what they could get. An
	// unreachable forge answers with an EMPTY list, and every number below is derived from that
	// list, so reporting anyway meant "3 remarks live only on the host" when the true figure was
	// fifteen, or silence about a merge whose whole conversation was unreadable. "Nothing was
	// said" and "I could not ask" are opposite facts, and this is the one place that can still
	// tell them apart.
	//
	// The error is a MALFORMED answer, never the unreachable host, and no comment comes with it.
	// The merge is still reported, its count stated unknown and the decode error named: one bad
	// record must not blank the only report this merge will get.
	comments, reached, malformed := bindings.ReviewCommentsReached(ctx, at)
	if !reached {
		// Not the job's failure to report: a forge that could not be reached is a fact about the
		// network, and raising it would mark this job failed on the trail every fifteen minutes
		// for as long as the reader is offline. The next tick asks again.
		return nil
	}

	// What arrived since the reader last had the conversation on screen. Ids rather than a count,
	// because a deleted remark plus a new one nets zero and the new one would never be reported.
	// The watermark is the READER's; see DiffReview.SeenComments for why it cannot be the job's.
	if unseen := (diff.Review{SeenComments: seen}).UnseenComments(comments); len(unseen) > 0 {
		recorder.AppendCall(ctx, m.CacheDir(), journal.Call{
			Time:      time.Now(),
			Kind:      journal.CallKindServerActivity,
			Origin:    jobtypes.Origin{EntryPoint: jobtypes.EntryPointServer},
			Workspace: m.Root(),
			Name:      "review.said",
			Outcome:   journal.OutcomeOK,
			// The ids ride along so the console can key its notification on exactly this set: the
			// job running again before the reader looks must not say the same thing twice.
			Preview: fmt.Sprintf("%s: %d: %s", at.Repo, len(unseen), strings.Join(unseen, ",")),
		})
	}

	if !at.Merged() {
		return nil
	}
	said := len(comments) + len(drafts)
	// A merge under a reader is worth reporting however little was said: the reader was in the
	// middle of it. The mark must have been set against THIS review; one left over from a branch
	// that has since moved to another pull request says nothing about this merge.
	underReader := reading.Matches(at)
	if said == 0 && !underReader && malformed == nil {
		// Merged with nothing said on it. There is no conversation to keep, and an event here
		// would train the reader to ignore the ones that matter. A forge that could not be
		// reached returned above rather than landing here, so this really is "nothing was said".
		return nil
	}
	preview := fmt.Sprintf("%s: %d", at.Repo, said)
	if malformed != nil {
		preview = fmt.Sprintf("%s: unknown, the review's comments could not be read: %v", at.Repo, malformed)
	}
	// Recorded before the mark is cleared: a crash between the two repeats the event on the next
	// tick, where clearing first would lose it for good.
	recorder.AppendCall(ctx, m.CacheDir(), journal.Call{
		Time:      time.Now(),
		Kind:      journal.CallKindServerActivity,
		Origin:    jobtypes.Origin{EntryPoint: jobtypes.EntryPointServer},
		Workspace: m.Root(),
		Name:      "review.merged",
		Outcome:   journal.OutcomeOK,
		Preview:   preview,
	})
	if !underReader {
		return nil
	}
	// A failure to clear is an error and not a warning: the next tick would count the merge
	// again with a duration that grew.
	cleared, err := store.ClearReadingIf(ctx, reading)
	if err != nil {
		return fmt.Errorf("server %s: clear the reading mark: %w", jobs.NameCheckReview, err)
	}
	if !cleared {
		// The mark changed or vanished since it was read, so another tick or the reader has
		// already dealt with it, and counting it here would count it twice.
		return nil
	}
	if tel := viewInternals(m).Telemetry(); tel != nil {
		tel.RecordReviewMergedWhileReading(ctx, reading.Elapsed(time.Now()).Seconds())
		shutdownOneShotTelemetry(ctx, tel)
	}
	return nil
}

// dropReading clears a mark the job has decided no longer counts, best-effort: the job already
// ignores the mark it read, so a failed clear costs one more look on the next tick and nothing else.
func dropReading(ctx context.Context, store *changeset.Store, mark changeset.ReadingMark) {
	if _, err := store.ClearReadingIf(ctx, mark); err != nil {
		slog.With(attr.Component("server")).WarnContext(ctx, "could not clear a stale reading mark", attr.Error(err))
	}
}

// shutdownOneShotTelemetry flushes the meters of a process that is about to exit. The SDK
// exports on an interval, so a counter recorded in the last moments of `magus server
// check-review` run from a shell would otherwise die with the process. A job the server runs for
// itself arrives with the server's workspace and its shared provider, which outlives the job and
// must not be shut down here.
func shutdownOneShotTelemetry(ctx context.Context, tel observability.Exporter) {
	if _, shared := magusFromContext(ctx); shared {
		return
	}
	// Bounded, and detached from ctx so a cancelled job still flushes: an unreachable collector
	// must not hold the process open.
	flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := tel.Shutdown(flushCtx); err != nil {
		slog.With(attr.Component("server")).WarnContext(ctx, "could not flush telemetry before exit", attr.Error(err))
	}
}

// serverHost is the running server's state, built by startServer.
var serverHost *server.Host

// startServer builds the server's host for `magus server` and starts it.
func startServer(ctx context.Context, cfg config.Config, rc runConfig) {
	serverHost = server.NewHost(server.HostDeps{
		Config:  cfg,
		Version: version,
		Build:   selfBuild,
		StatusBase: func() daemon.Base {
			return daemon.Base{
				Telemetry: server.BuildTelemetryStatus(globalCfg.Telemetry),
				Cache:     server.BuildCacheStatus(globalCfg.Cache),
				Build: daemon.Build{
					SelfUpdate: selfUpdateCompiled,
				},
			}
		},
		Load:         loadMagus,
		Place:        jobPlace,
		BrokerClient: newBrokerClient,
		ServeRead:    serveGraphRead,
		Registry: server.RegistryDeps{
			Open:         openWorkspace,
			LeaseOf:      boundLease,
			LeasedBroker: leasedBrokerClient,
			Dispatch: server.Dispatch{
				WithMagus: withMagus,
				Adopted: func(ctx context.Context, root string, args []string) error {
					return dispatchAdopted(ctx, root, rc, args)
				},
				Job: func(ctx context.Context, root string, args []string) error {
					return dispatchJob(ctx, root, rc, args)
				},
			},
		},
	})
	serverHost.Start(ctx)
}

// openWorkspace opens root the way every registry workspace is opened.
func openWorkspace(root string, lim *budget.Limiter, b *broker.Client, tel observability.Provider) (*magus.Magus, error) {
	cfg, err := server.LoadWorkspaceConfig(root)
	if err != nil {
		return nil, fmt.Errorf("load config %s: %w", root, err)
	}
	// Warm server workspaces record OTel metrics so the /dashboard can read live
	// cache/pool/target numbers as OTLP. Every workspace shares the server's single
	// provider (workspace.WithTelemetryProvider), so counts survive eviction and the bridge Magus reads
	// them; only if none was supplied do we build a per-workspace collector.
	metricsOpt := magus.WithMetricsCollection()
	if tel != nil {
		metricsOpt = workspace.WithTelemetryProvider(tel)
	}
	opts := append(cliOptions(),
		workspace.WithLoadedConfig(cfg),
		// The version lets a load failure that looks like a stale server say so.
		magus.WithVersion(version),
		workspace.WithLimiter(lim),
		metricsOpt,
	)
	// b carries root's lease (the registry's leaseBroker). A workspace whose broker setting is
	// off gets none, since Open refuses a client it would not use; a registry built
	// without one (every test that does) leaves Open to its own.
	if b != nil && cfg.Broker.Resolved() != types.BrokerOff {
		opts = append(opts, magus.WithBroker(b))
	}
	// context.Background(): workspace goroutines must outlive individual RPC contexts.
	m, err := magus.Open(context.Background(), root, opts...)
	if err != nil {
		return nil, fmt.Errorf("open workspace %s: %w", root, err)
	}
	return m, nil
}

// boundLease is the lease root's checkout record binds, "" for none. Unlike checkoutLease,
// no claim counts: one workspace serves every run against root, whatever it names.
func boundLease(root string) string {
	loc, err := jobPlace(root)
	if err != nil {
		slog.With(attr.Component("server")).Warn("the daemon charges this workspace's runs to no lease: its job store cannot be placed",
			slog.String("root", root), attr.Error(err))
		return ""
	}
	lease, _ := jobs.ActingLease(loc, "")
	return lease
}

// leasedBrokerClient is a broker client of the daemon's own for one lease's runs.
func leasedBrokerClient(lease string) *broker.Client {
	return newBrokerClient(false, broker.WithLease(lease))
}
