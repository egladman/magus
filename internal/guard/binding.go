package guard

import (
	"cmp"
	"context"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/internal/commands"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/libs/clikit/command"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
)

// caller is who this call comes from, as the job store keys a binding.
func (who hookAttribution) caller() jobs.Caller {
	return jobs.Caller{Host: who.Host, Session: who.Session, Agent: who.Agent}
}

// boundJob is the caller's own record, tombstone included: for an identified caller the
// one keyed on its host, session and agent, else this checkout's. Zero when none
// answers, or when the store refused the exec that wrote it.
func boundJob(who hookAttribution, at location) jobs.Binding {
	if who.caller().Identified() && at.workspace == "" {
		return jobs.Binding{}
	}
	b := jobs.NewStore(at.jobs()).Binding(who.caller())
	if b.Job == "" || b.Gone || who.Agent != "" {
		return b
	}
	// Only a spawn hands out a row before its exec, and only to a subagent.
	if row, ok := leaseRow(context.Background(), at, b.Job); ok && row.State == jobtypes.StateDeclared {
		return jobs.Binding{}
	}
	return b
}

// resolveActingLease is the lease a call acts under. See [resolveLease].
func resolveActingLease(who hookAttribution, at location, explicit string) (string, jobtypes.LeaseSource) {
	return resolveLease(who, explicit, boundJob(who, at).Job)
}

// resolveLease resolves by jobs.LeaseQuery with the caller's bound record. A tombstone's
// job answers, naming the job the binding ended on. Exact: a host hands a subagent its
// parent's session id, so a fallback would grade it as its parent.
func resolveLease(who hookAttribution, explicit, bound string) (string, jobtypes.LeaseSource) {
	q := jobs.LeaseQuery{Flag: explicit, Claim: who.claimedLease()}
	if who.caller().Identified() {
		q.CallerJob = bound
	} else {
		q.CheckoutJob = bound
	}
	return q.Resolve()
}

// claimedLease is the lease who says it acts under, or its process's BAGGAGE when the
// request made no claim.
func (who hookAttribution) claimedLease() string {
	return cmp.Or(who.claim, recorder.LeaseFromEnv())
}

// CallAuthority is where a call's policy loads and the revision its approved
// sources are read at (ADR 0045, sections 3 and 6).
type CallAuthority struct {
	// Lease is the row the call acts under, "" for none.
	Lease string
	// Checkout is the row's checkout, which its policy loads from. "" loads
	// the caller's own.
	Checkout string
	// Revision is the authority's, "" for the checkout's committed revision.
	Revision string
	// Store is the [storeCheckout] of a row that records no checkout, "" otherwise.
	Store string
}

// ResolveAuthority resolves req's lease as Judge does, before any policy
// loads, so every door loads the row's. base locates the job store: its
// CacheDir and JobReader. A call with no row keeps its checkout and takes
// req.Authority. ADR 0015 is unchanged: a path in the call still resolves
// where its line runs.
func ResolveAuthority(ctx context.Context, base Dependencies, req Request) CallAuthority {
	unleased := CallAuthority{Revision: req.Authority}
	if req.PendingRow != nil {
		// A fork grading its check has no authority until the store writes it.
		unleased.Lease = req.PendingRow.ID
		return unleased
	}
	who := hookAttribution{Host: req.Host, Form: req.Form, Session: req.Session, Agent: req.Agent, Transcript: req.Transcript, claim: req.Claim}
	if filepath.IsAbs(req.Dir) {
		ctx = withHookContext(ctx, base, req.Dir)
	}
	if env, ok := decodeHookEnvelope(req.Input, req.Tools); ok {
		ctx = withHookContext(ctx, base, env.Cwd)
		who = who.withEnvelopeCaller(env.Who, false)
	} else {
		who = who.withTranscriptCaller(false)
	}
	at := hookLocation(ctx, base)
	if at.cacheDir == "" && at.rows == nil {
		return unleased
	}
	binding := bindingUnlessEnded(ctx, at, who, boundJob(who, at))
	lease, _ := resolveLease(who, req.Lease, binding.Job)
	unleased.Lease = lease
	row, ok := leaseRow(ctx, at, lease)
	if !ok {
		return unleased
	}
	store, _ := storeCheckout(row)
	return CallAuthority{Lease: lease, Checkout: rowCheckout(row), Revision: authorityRevision(pinnedAuthority(row)), Store: store}
}

// rowCheckout is the checkout row's holder works in, "" when none stands.
// A checkout gone from disk ends its row, so the caller's own judges it.
func rowCheckout(row jobtypes.Job) string {
	dir := row.CheckoutRoot
	if row.Worktree != nil && row.Worktree.Removed == 0 {
		dir = cmp.Or(row.Worktree.Root, dir)
	}
	if fi, err := os.Stat(dir); dir == "" || err != nil || !fi.IsDir() {
		return ""
	}
	return dir
}

// execTarget is the job a command line takes, through `magus job exec <job>` or a client
// script's magus\job.register, or "" when it takes none.
func execTarget(command string) string {
	cmds, ok := ParseCommands(command)
	if !ok {
		return ""
	}
	for _, c := range cmds {
		if c.Name == hint.ToolClient.String() {
			if params := mcpParams(c.Args); params["op"] == jobOpRegister {
				return strings.TrimSpace(params["id"])
			}
			continue
		}
		if path.Base(c.Name) != "magus" || magusFlag(c.Args, "h") || magusFlag(c.Args, "help") {
			continue
		}
		if hint.JobExec.MatchedBy(magusSubcommandWords(c.Args)) {
			return execOperand(c.Args)
		}
	}
	return ""
}

// execOperand is the job a `magus job exec` argv names: its first word after the verb,
// with the value of every flag that takes one skipped, the verb's own `--base` included.
// magusSubcommandWords knows only the global flags, so it reads `--base <rev>`'s value as
// the job.
func execOperand(args []string) string {
	var words []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if len(a) < 2 || a[0] != '-' {
			words = append(words, a)
			continue
		}
		name, _, joined := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if !joined && execFlagTakesValue(name) {
			i++
		}
	}
	if len(words) < 3 {
		return ""
	}
	return words[2]
}

// execFlagTakesValue reports whether name is a global flag or a `magus job exec` flag that
// takes a value, read from the registry the CLI parses with.
func execFlagTakesValue(name string) bool {
	if takes, known := MagusFlagTakesValue(name); known {
		return takes
	}
	for _, group := range commands.Root.Spec.Children {
		if group.Name != hint.JobExec.Head() {
			continue
		}
		for _, verb := range group.Children {
			if verb.Name != hint.JobExec.Leaf() {
				continue
			}
			i := slices.IndexFunc(verb.Flags, func(f command.Flag) bool { return f.Name == name })
			return i >= 0 && verb.Flags[i].Kind != command.Bool
		}
	}
	return false
}

// bindOnExec records that the caller acts under the job command takes, when it takes a
// live one its record does not already name. It runs only on a command the guard lets
// through, and is the one place a binding is made outside a spawn.
//
// The GUARD records it, not `magus job exec`: a binding is a fact about who is acting, and
// only the hook reads the host's session and agent ids. The CLI knows neither, so every
// binding it wrote was keyed on the checkout, and one subagent's exec there graded its
// parent as that subagent from the parent's next call.
//
// Whether the caller may take the job is decided before this runs: denyLeaseScopedRebind
// refuses another job while the one it holds is still declared or running.
//
// An exec the store will refuse binds nobody. A row ended with
// its session reads terminal here, and the exec takes it back.
func bindOnExec(ctx context.Context, at location, who hookAttribution, command string) {
	id := execTarget(command)
	if !jobtypes.ValidID(id) {
		return
	}
	rows, err := leaseRows(ctx, at)
	if err != nil {
		return
	}
	i := slices.IndexFunc(rows, func(row jobtypes.Job) bool { return row.ID == id })
	if i < 0 || rows[i].PausedAt(time.Now().Unix()) {
		return
	}
	if who.caller().Identified() && at.workspace == "" {
		return
	}
	store := jobs.NewStore(at.jobs())
	if here, placed := execCheckout(command, at); placed {
		if store.ExecRefusal(ctx, rows[i], here) != nil {
			return
		}
	} else if !rows[i].State.Live() {
		return
	}
	if store.Bound(who.caller()) != id {
		_ = store.Bind(who.caller(), id)
	}
	// A row the caller takes itself is no longer one it handed out, so its `job exit`
	// leaves the caller orchestrating only what others still hold.
	if at.cacheDir != "" {
		facts := hint.NewGate(at.cacheDir, who.factsKey())
		if st := readCostState(facts); st.forget(id) {
			writeCostState(facts, st)
		}
	}
}

// execCheckout is the workspace a line's `job exec` runs in. placed is false
// when the line cannot say, such as a cd through a variable.
func execCheckout(command string, at location) (string, bool) {
	calls, ok := locateCalls(command, DialectBash, cmp.Or(at.dir, at.workspace), isMagusInvocation, false)
	if !ok {
		return "", false
	}
	for _, c := range calls {
		if !hint.JobExec.MatchedBy(magusSubcommandWords(c.inv.Args)) {
			continue
		}
		dir, placed := magusCallDir(c)
		if !placed {
			return "", false
		}
		root, err := workspace.FindRoot(dir)
		return root, err == nil
	}
	return at.workspace, at.workspace != ""
}

// releaseOnEnd unbinds the caller from each job `job reap` or `job rm` ends, before
// the command runs. An exited row grades a worker's writes, so `job exit` keeps the
// binding. A root goes to orchestrating, so its exit releases.
func releaseOnEnd(at location, who hookAttribution, command string) {
	if who.caller().Identified() && at.workspace == "" {
		return
	}
	cmds, ok := ParseCommands(command)
	if !ok {
		return
	}
	verbs := []hint.Command{hint.JobReap, hint.JobRm}
	if who.Session != "" && who.Agent == "" {
		verbs = append(verbs, hint.JobExit)
	}
	var store *jobs.Store
	for _, c := range cmds {
		// A help, schema or dry-run read ends nothing.
		if path.Base(c.Name) != "magus" || magusFlag(c.Args, "h", "help", "schema", "dry-run") {
			continue
		}
		words := magusSubcommandWords(c.Args)
		for _, verb := range verbs {
			if !verb.MatchedBy(words) {
				continue
			}
			operands, _ := verbArgv(c.Args, verb)
			if len(operands) == 0 || !jobtypes.ValidID(operands[0]) {
				continue
			}
			if store == nil {
				store = jobs.NewStore(at.jobs())
			}
			store.Release(who.caller(), operands[0])
		}
	}
}

// bindingUnlessEnded is b, or no binding when b names a job that ended in a verdict (pass,
// fail or no_return), for the caller to release. A wait ends a job from its orchestrator's
// session, so releaseOnEnd never sees the holder's call; the holder's own next call
// releases it instead.
//
// An exited row still holds its holder, since a rejected wait sends it back to the same
// paths, until the caller claims another job still declared or running. The
// holder filed its result, so nothing of the exited job is left to grade, and keeping the
// binding graded a resumed worker under the job it had finished. A binding to a job in
// flight still outranks the claim: a worker cannot rewrite its own grading from a shell.
func bindingUnlessEnded(ctx context.Context, at location, who hookAttribution, b jobs.Binding) jobs.Binding {
	if b.Job == "" || b.Gone {
		return b
	}
	rows, err := leaseRows(ctx, at)
	if err != nil {
		return b
	}
	state := func(id string) jobtypes.State {
		if i := slices.IndexFunc(rows, func(row jobtypes.Job) bool { return row.ID == id }); i >= 0 {
			return rows[i].State
		}
		return ""
	}
	switch held := state(b.Job); {
	case held.Terminal():
		return jobs.Binding{}
	case held == jobtypes.StateExited:
		if claim := who.claimedLease(); claim != b.Job && state(claim).Editing() {
			return jobs.Binding{}
		}
	}
	return b
}
