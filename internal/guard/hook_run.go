package guard

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/libs/clikit/exit"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/project"
	"github.com/egladman/magus/types"
)

// RunHook judges one hook call whose command line parsed to call. The CLI reports a deny
// reason on stderr for machine-readable output, while a host adapter has already carried
// that reason in its host reply and must not leak a second, non-protocol message into the
// host's hook stream.
func (e HookEnv) RunHook(ctx context.Context, call HookCall, in io.Reader, out, errOut io.Writer) error {
	sf, opts := call.Flags, call.Output
	ctx, started := takeHookStamps(ctx)
	ctx, cancelInherited, deadlineErr := takeDelegation(ctx)
	defer cancelInherited()
	if sf.AfterCall {
		afterCall(ctx, in)
		return nil
	}
	// A deadline the handing magus spent is answered as a deny, never as an exit: a host
	// reads a failed guard as no verdict. --observe and --message carry no verdict to deny.
	if deadlineErr != nil && !sf.Observe && !sf.Message && sf.Duration == 0 {
		verdict := verdict.Judgment{
			APIVersion: agent.GuardAPIVersion,
			Decision:   verdict.Deny,
			Reason:     fmt.Sprintf("%s\nNothing was judged, so this call is blocked rather than cleared. Retry it.", deadlineErr.Error()),
		}
		if err := e.writeVerdict(out, opts, verdict); err != nil {
			return err
		}
		return verdictExit(errOut, opts, verdict)
	}

	input, readError := shellInput(in, call.Operands)
	if exit.Code(readError) == exit.Usage {
		return readError
	}
	// A failed read is not an empty input, and collapsing the two cleared every
	// command whose payload arrived truncated. Answered as a deny so the exit is 2,
	// which is what the manpage promises: deny and unreadable input share the code,
	// so a host that blocks on 2 fails closed in both cases. --observe and --message are
	// exempt because they carry no verdict: there is nothing to fail closed about, and
	// the documented contract is that they always exit 0.
	if readError != nil && !sf.Observe && !sf.Message && sf.Duration == 0 {
		verdict := verdict.Judgment{
			APIVersion: agent.GuardAPIVersion,
			Decision:   verdict.Deny,
			// "from stdin" is accurate whichever way this command is called: an operand
			// is read off argv and cannot fail, so a read error is always the piped path.
			Reason: fmt.Sprintf("magus shell could not read its input from stdin: %s\nNothing was judged, so this call is blocked rather than cleared. Retry it.", readError.Error()),
		}
		if err := e.writeVerdict(out, opts, verdict); err != nil {
			return err
		}
		return verdictExit(errOut, opts, verdict)
	}
	var judge, judgeRoot string
	if sf.Transport != "" {
		handled, declined, err := e.delegateToCheckout(ctx, call.Argv, input, opts, out, errOut)
		if handled {
			return err
		}
		judge, judgeRoot = declined.note, e.unloadableCheckout(ctx, declined.root)
	}
	judge, judgeRoot, placementErr := e.judgeAt(ctx, call, input, judge, judgeRoot)
	if placementErr != nil {
		return e.unplacedHook(ctx, call, placementErr, out, errOut)
	}
	// An environment or magus.yaml this magus cannot read loads no policy, so nothing
	// judges the call: only the workspace's repair passes, as the glue's startup answers.
	envRefusal, _ := ctx.Value(envRefusalKey{}).(error)
	staleConfig, _ := ctx.Value(staleConfigKey{}).(error)
	if cause := cmp.Or(envRefusal, staleConfig); cause != nil && !sf.Observe && !sf.Message && sf.Duration == 0 {
		root, _ := e.FindRoot(judgeRoot)
		answer, reason := UnjudgedEvent(root, input, cause)
		verdict := verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: answer.Decision(), Reason: reason, Rule: answer.Rule()}
		if verdict.Decision == "advise" {
			verdict.Reason, verdict.Context = "", reason
		}
		if err := e.writeVerdict(out, opts, verdict); err != nil {
			return err
		}
		return verdictExit(errOut, opts, verdict)
	}
	// A hook's stdout is the host's pipe; a terminal on it means someone typed this.
	window := call.Window
	entry := job.EntryPointHook
	if window != "" {
		entry = job.EntryPointCLI
	}
	req := Request{
		Input:      input,
		IsPath:     sf.Path,
		Observe:    sf.Observe,
		Message:    sf.Message,
		Lease:      sf.Lease,
		Host:       sf.AgentName,
		Form:       sf.Transport,
		Session:    strings.TrimSpace(sf.Session),
		Agent:      strings.TrimSpace(sf.Agent),
		Window:     window,
		Transcript: sf.Transcript,
		Event:      sf.Event,
		// Declared by the wiring, because only a glue that renders the host's approval
		// prompt can say so, and one that predates ask renders it as an allow.
		RendersAsk:     sf.RendersAsk,
		RendersContext: sf.RendersContext,
		// The call's own word on how the host runs it.
		CallBackground: sf.CallBackground,
		CallTimeout:    sf.CallTimeout,
		ToolMs:         sf.Duration.Milliseconds(),
		CallDigest:     sf.CallDigest,
		DryRun:         call.DryRun,
		ResultDigest:   sf.ResultDigest,
	}
	// A misnamed host is refused, never judged as another.
	// --observe and --message carry no verdict, so they log it.
	limits, known, refusal := e.applyHostFacts(ctx, &req)
	ctx, cancel := WithHookDeadline(withHookBudget(ctx, hookBudget(limits, known)))
	defer cancel()
	if refusal != nil {
		if !sf.Observe && !sf.Message && sf.Duration == 0 {
			verdict := verdict.Judgment{
				APIVersion: agent.GuardAPIVersion,
				Decision:   verdict.Deny,
				Reason: fmt.Sprintf("%s\nNothing was judged, so this call is blocked rather than cleared.\nNext: %s",
					refusal.err.Error(), refusal.next.Run),
				NextSteps: remedies([]types.NextStep{refusal.next}),
			}
			if err := e.writeVerdict(out, opts, verdict); err != nil {
				return err
			}
			return verdictExit(errOut, opts, verdict)
		}
		slog.WarnContext(ctx, "the hook entry names the wrong harness",
			attr.Error(refusal.err), attr.Notice(""), attr.Component("magus shell"))
	}
	ctx, placementErr = e.withJudgeLocation(ctx, judgeRoot)
	if placementErr != nil {
		return e.unplacedHook(ctx, call, placementErr, out, errOut)
	}
	// Marked before the rules load, so a hook its host kills while loading them is still
	// reported to the session's next judgment.
	ctx = BeginJudgment(ctx, e.CacheDir(""), req)
	ctx = recorder.ContextWithEntryPoint(ctx, entry)
	// The spell catalog is compiled in, so the raw-tool rule judges a lapsed call too.
	base := Dependencies{CacheDir: e.CacheDir(""), BinaryVersion: e.Version, Spells: project.DefaultSpellRegistry().All}
	base.Binary, _ = e.BinaryPath() // an unresolved binary leaves Binary empty, which the rules read as unknown
	ctx = agent.ContextWithToolRows(ctx, req.Tools)
	ctx, finishSnapshot := WithPolicySnapshotWrite(ctx)
	verdict, handed, exitErr := e.judgeOrHandOn(ctx, call, base, req, judgeRoot, input, out, errOut)
	// -q and -s mean the exit code IS the answer, which this command can honor exactly
	// because its whole output is one verdict. They bound a run's progress chatter
	// everywhere else; here there is no progress, so suppressing the verdict is the only
	// reading that leaves them meaning anything at all. A script asking "would this be
	// refused" wants the status and nothing on its stdout.
	if !handed {
		verdict = routeDeny(ctx, limits, known, judgedBy(verdict, e.saidOnce(judgeRoot, req, judge)))
	}
	switch {
	case handed:
	case call.Quiet:
		exitErr = verdictExit(io.Discard, opts, verdict)
	default:
		if err := e.writeVerdict(out, opts, verdict); err != nil {
			return err
		}
		exitErr = verdictExit(errOut, opts, verdict)
	}
	if err := finishSnapshot(ctx, snapshotBudget(limits, known, started)); err != nil {
		slog.WarnContext(ctx, "this judgment's degraded record was not written, so no later step sees what it went without",
			attr.Error(err), attr.Component("magus shell"))
	}
	return exitErr
}

// afterCall reads a finished call's envelope. The call already ran, so a failure here is
// logged and never denied.
//
// TODO: file the attention requests the envelope's reply names.
func afterCall(ctx context.Context, in io.Reader) {
	log := slog.With(attr.Component("magus shell"))
	if _, err := readGuardInput(in); err != nil {
		log.WarnContext(ctx, "the after-call payload could not be read", attr.Error(err))
	}
	log.WarnContext(ctx, "--after-call files nothing yet, so an attention request this call emitted stays unfiled")
}

// judgeOrHandOn judges req here. A judgment that refuses the call can offer
// its row's store checkout binary, which then judges it instead; handed says so.
func (e HookEnv) judgeOrHandOn(ctx context.Context, call HookCall, base Dependencies, req Request, judgeRoot, input string, out, errOut io.Writer) (v verdict.Judgment, handed bool, err error) {
	ctx, offered := withStoreJudge(ctx)
	// The rules load inside the bound too: a magusfile's imports parse to the end however
	// long they take.
	v = JudgeWithin(ctx, base, req, func(ctx context.Context) verdict.Judgment {
		// A leased call is judged by its row's checkout and authority, so
		// the lease resolves before the policy loads.
		deps, _ := e.loadDependenciesAt(ctx, judgeRoot, ResolveAuthority(ctx, base, req))
		stopJudge := e.phase(ctx, "guard.judge")
		defer stopJudge()
		return Judge(ctx, deps, req)
	})
	handed, note, err := e.delegateToStore(ctx, call, offered.binary(), v, input, out, errOut)
	return judgedBy(v, note), handed, err
}

// unplacedHook blocks a call whose checkout could not be verified.
func (e HookEnv) unplacedHook(ctx context.Context, call HookCall, cause error, out, errOut io.Writer) error {
	if call.Flags.Observe || call.Flags.Message || call.Flags.Duration != 0 {
		slog.WarnContext(ctx, "the hook could not place the call", attr.Error(cause), attr.Component("magus shell"))
		return nil
	}
	denied := verdict.Judgment{APIVersion: agent.GuardAPIVersion, Decision: verdict.Deny, Reason: cause.Error()}
	if err := e.writeVerdict(out, call.Output, denied); err != nil {
		return err
	}
	return verdictExit(errOut, call.Output, denied)
}

// withJudgeLocation pins the lease lookup to the policy's checkout.
// Judge resolves relative operands from the envelope's cwd or workdir.
func (e HookEnv) withJudgeLocation(ctx context.Context, root string) (context.Context, error) {
	if root == "" {
		return ctx, nil
	}
	cache, err := e.CacheDir(root)(root)
	if err != nil {
		return ctx, fmt.Errorf("cannot resolve the guard cache for %s: %w", root, err)
	}
	if cache == "" {
		return ctx, fmt.Errorf("the guard cache path for %s is empty", root)
	}
	return WithLocation(ctx, cache, root, root), nil
}

// judgeAt is the note naming the binary that judges, and the checkout it judges in, from
// the note and root a declined hand-off left.
func (e HookEnv) judgeAt(ctx context.Context, call HookCall, input, note, root string) (string, string, error) {
	if root != "" {
		return note, root, nil
	}
	by := delegatedBy(ctx)
	self, err := e.HookBinaryPath()
	if err == nil {
		root = ownCallCheckout(input, self, by != "")
	}
	if by != "" {
		if err != nil {
			return "", "", fmt.Errorf("cannot verify the binary that %s handed this call to: %w", by, err)
		}
		if root == "" {
			if store := e.leaseStoreCheckout(ctx, call, input); store != "" && sameFile(self, filepath.Join(store, "magus")) {
				return fmt.Sprintf("Judged by %s, the ./magus of %s, the checkout the job store names for this call's job, which %s handed the call to.", self, store, by), "", nil
			}
			return "", "", fmt.Errorf("%s handed this call to %s, which cannot verify the destination: set the tool's workdir to the intended checkout or use matching magus builds", by, self)
		}
		note = fmt.Sprintf("Judged by %s, this checkout's own ./magus, which %s handed the call to.", self, by)
	}
	return note, root, nil
}

// snapshotBudget is what a hook may spend on a snapshot write its judgment
// left over. The host's hook timeout less a second bounds the whole hook.
// A host that declares no timeout gets no wait.
func snapshotBudget(limits types.Limits, known bool, started time.Time) time.Duration {
	if !known || limits.HookTimeoutMs <= 0 {
		return 0
	}
	return time.Duration(limits.HookTimeoutMs)*time.Millisecond - time.Second - time.Since(started)
}

// shellInput resolves the command from the operand a person typed, or from stdin when
// they typed none.
//
// The operand wins, and stdin is not consulted when one is present: a person running this
// from a terminal has stdin attached to their keyboard, and reading it would hang on a
// command that was already supplied. Several operands means the quotes were left off,
// which is worth saying rather than judging the first word alone, because judging `go`
// and clearing it would report a pass for a command nobody ran.
func shellInput(in io.Reader, operands []string) (string, error) {
	switch len(operands) {
	case 0:
		return readGuardInput(in)
	case 1:
		return operands[0], nil
	default:
		return "", exit.Usagef("magus shell: quote the whole command as one argument: magus shell '%s'",
			strings.Join(operands, " "))
	}
}
