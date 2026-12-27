package guard

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/libs/codec/json"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
)

// hookStartLag is how long after a call ends its hook may start. A host reports how long
// the call ran, never when it ended.
const hookStartLag = 10 * time.Second

// afterCall files the attention requests a finished call emitted, as the caller its
// envelope names. ended is when this hook started. The call already ran, so a failure is
// logged and never denied.
func (e HookEnv) afterCall(ctx context.Context, call HookCall, in io.Reader, ended time.Time) {
	log := slog.With(attr.Component("magus shell"))
	unfiled := func(why string) {
		log.WarnContext(ctx, "an attention request stays unverified: "+why)
	}
	sf := call.Flags
	input, err := readGuardInput(in)
	if err != nil {
		log.WarnContext(ctx, "the after-call payload could not be read", attr.Error(err))
		return
	}
	var envelope hookEnvelope
	if err := json.Unmarshal([]byte(input), &envelope); err != nil {
		log.WarnContext(ctx, "the after-call payload is not a host's envelope", attr.Error(err))
		return
	}
	nonces := jobs.EmittedIn(envelope.ToolResponse)
	if len(nonces) == 0 {
		return
	}
	if call.DryRun {
		unfiled("a dry run files nothing")
		return
	}

	req := Request{Input: input, Host: sf.AgentName}
	limits, known, refusal := e.applyHostFacts(ctx, &req)
	if refusal != nil {
		unfiled(refusal.err.Error())
		return
	}
	ctx, cancel := WithHookDeadline(withHookBudget(ctx, hookBudget(limits, known)))
	defer cancel()
	env, ok := decodeHookEnvelope(input, req.Tools)
	if !ok || env.NothingToJudge || env.IsPath || env.IsSpawn || env.IsContinue || env.Enters || env.MCPTool != "" || env.Read != "" {
		unfiled("the call that printed it ran no shell command")
		return
	}
	who := hookAttribution{Host: sf.AgentName, Session: strings.TrimSpace(sf.Session), Agent: strings.TrimSpace(sf.Agent), Transcript: sf.Transcript}.withEnvelopeCaller(env.Who, false)
	switch {
	case who.conflictingCaller:
		unfiled("the hook's flags and its envelope name different callers")
		return
	case !who.caller().Identified():
		unfiled("the host named neither a session nor an agent")
		return
	case !filepath.IsAbs(env.Cwd):
		unfiled("the host did not say where the call ran")
		return
	}
	window := callWindow{ended: ended}
	if sf.Duration > 0 {
		window.began = ended.Add(-sf.Duration - hookStartLag)
	}
	deps := Dependencies{CacheDir: e.CacheDir(""), BinaryVersion: e.Version}
	left := fileEmissions(hookContextAt(ctx, deps, env.Cwd), deps, env, who, nonces, window)
	if len(left) > 0 {
		unfiled("no magus command on this call's line emitted it")
	}
}

// callWindow is when a finished call ran. A zero began is unknown.
type callWindow struct{ began, ended time.Time }

// holds reports whether ms, in unix milliseconds, falls in the window.
func (w callWindow) holds(ms int64) bool {
	return ms <= w.ended.UnixMilli() && (w.began.IsZero() || ms >= w.began.UnixMilli())
}

// fileEmissions files each emission of nonces that a magus call on env's line made, as
// who's, and returns the nonces no such call made. One that fails to file is logged.
func fileEmissions(ctx context.Context, deps Dependencies, env hookRequest, who hookAttribution, nonces []string, window callWindow) []string {
	log := slog.With(attr.Component("magus shell"))
	calls, _ := locateCalls(env.Value, DialectBash, env.Cwd, isMagusInvocation, false)
	for _, c := range calls {
		dir, placed := magusCallDir(c)
		if !placed {
			continue
		}
		root, err := workspace.FindRoot(dir)
		if err != nil {
			continue
		}
		at := hookLocation(ctx, deps)
		if !samePath(at.workspace, root) {
			at = hookLocationAt(deps, root)
		}
		pending, err := jobs.PendingAttention(ctx, root)
		if err != nil {
			log.WarnContext(ctx, "what was raised could not all be read", attr.Error(err))
		}
		for _, emission := range pending {
			if !slices.Contains(nonces, emission.Nonce) || !emittedBy(emission, c, root, window) {
				continue
			}
			nonces = slices.DeleteFunc(slices.Clone(nonces), func(n string) bool { return n == emission.Nonce })
			loc := at.jobs()
			loc.Root = emission.Root
			if _, err := jobs.FileEmitted(ctx, loc, emission.Nonce, attentionCaller(ctx, who, at), capturedRunIn(at.cacheDir)); err != nil {
				log.WarnContext(ctx, "an attention request could not be filed, so it stays unverified", attr.Error(err))
			}
		}
	}
	return nonces
}

// emittedBy reports whether c, a magus call in the workspace at root, is the process that
// emitted e.
func emittedBy(e jobs.Emission, c locatedCall, root string, window callWindow) bool {
	dir, placed := processDir(c)
	return placed && len(e.Argv) > 0 && isMagusInvocation(hint.Invocation{Name: e.Argv[0]}) &&
		slices.Equal(e.Argv[1:], c.inv.Args) && samePath(e.Dir, dir) && samePath(e.Root, root) && window.holds(e.Time)
}

// processDir is the working directory of c's process. Only a -C given to `magus buzz`
// changes it: --root, and -C elsewhere, pick a workspace and move nothing.
func processDir(c locatedCall) (string, bool) {
	args := c.inv.Args
	c.inv.Args = nil
	if words := magusSubcommandWords(args); len(words) > 0 && words[0] == hint.Buzz.Head() {
		c.inv.Args = args[slices.Index(args, words[0])+1:]
	}
	return magusCallDir(c)
}

// attentionCaller is who as the hook vouches for it, with the job its own record binds it
// to. A caller with no live binding holds none, whatever its BAGGAGE claims.
func attentionCaller(ctx context.Context, who hookAttribution, at location) jobs.AttentionCaller {
	by := jobs.AttentionCaller{Origin: recorder.StampOrigin(ctx, jobtypes.Origin{
		EntryPoint: jobtypes.EntryPointHook, Harness: who.Host, Session: who.Session, Agent: who.Agent,
	})}
	if held := bindingUnlessEnded(ctx, at, who, boundJob(who, at)); held.Job != "" && !held.Gone {
		by.Lease, by.LeaseFrom = resolveLease(who, "", held.Job)
	}
	return by
}

// capturedRunIn resolves an output ref against the store under cacheDir, and only that one.
func capturedRunIn(cacheDir string) jobs.AttemptResolver {
	return func(_ context.Context, ref string) (jobtypes.CapturedRun, error) {
		desc, err := cache.NewOutputStore(cacheDir).DescriptorByRef(ref)
		if errors.Is(err, fs.ErrNotExist) {
			return jobtypes.CapturedRun{}, nil
		}
		if err != nil {
			return jobtypes.CapturedRun{}, err
		}
		return desc.JobAttempt(ref), nil
	}
}
