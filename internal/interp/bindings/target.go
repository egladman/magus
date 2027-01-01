package bindings

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/handler/mcp/origin"
	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/proc"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/internal/service"
	"github.com/egladman/magus/internal/workspace"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/libs/safetyscissors/budget"
	"github.com/egladman/magus/libs/safetyscissors/journal"
	"github.com/egladman/magus/libs/secrets"
	"github.com/egladman/magus/project"
	"github.com/egladman/magus/types"
)

// externalTarget names one target of another project: the {project, target}
// pair a cross-project handle stands for.
type externalTarget struct {
	Project string // project path as written after "project/" in the import
	Target  string // kebab-normalized target name
}

// externalHandles is a session's registry of cross-project target handles: the
// function values a `import "project/<path>"` module binds for each of the
// dependency's targets (see resolveProjectImport), paired with the target each
// dispatches. ctx.needs matches a passed function against it by value
// identity to recover the {project, target} the handle stands for; the handle
// itself stays an ordinary callable, so `gopherbuzz.build()` also just works.
// A linear scan is fine: a magusfile imports a handful of projects at most.
type externalHandles struct {
	vals    []vm.Value
	targets []externalTarget
}

func (e *externalHandles) register(v vm.Value, dep externalTarget) {
	e.vals = append(e.vals, v)
	e.targets = append(e.targets, dep)
}

func (e *externalHandles) lookup(v vm.Value) (externalTarget, bool) {
	for i, hv := range e.vals {
		if hv.Equal(v) {
			return e.targets[i], true
		}
	}
	return externalTarget{}, false
}

// buildCache assembles magus.cache for a magusfile. Today it exposes remote(),
// which wires an imported spell as the cross-shard remote cache backend:
//
//	import "spells/github/actions" as github
//	magus.cache.remote(github)
//
// The import already registered the spell (with handler op support, for a Buzz
// spell); remote() just records its name in the evaluation's choices, and magus.Open
// resolves it by name once every magusfile has been evaluated. Outside a magusfile
// evaluation it is an error, not a no-op. The spell must expose
// get_artifact/put_artifact handler ops (and optionally enabled()).
func buildCache(ctx context.Context, obs buzz.DirectObserver) vm.Value {
	cache := vm.NewMap()
	cache.MapSet("remote", directVal(obs, "magus.cache.remote", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) == 0 || !args[0].IsMap() {
			return vm.Null, fmt.Errorf(`magus\cache.remote: expected an imported spell handle`)
		}
		nv, ok := args[0].MapGet("name")
		if !ok || !nv.IsString() || nv.AsString() == "" {
			return vm.Null, fmt.Errorf(`magus\cache.remote: argument is not a spell handle (no name)`)
		}
		if err := interp.RecordRemoteBackend(ctx, nv.AsString()); err != nil {
			return vm.Null, err
		}
		return vm.Null, nil
	}))
	return cache
}

// buildCI assembles magus.ci for a magusfile. It exposes provider(),
// which wires an imported spell as this workspace's CI provider:
//
//	import "spells/github/actions" as github
//	magus.ci.provider(github)
//
// The spell supplies job-log structure for whatever CI system it targets: fold
// markers, pull-request annotations, and a suggested concurrency. Every op is
// optional, because providers differ in what they support at all.
//
// A declared provider wins over magus's built-ins.
func buildCI(_ context.Context, obs buzz.DirectObserver) vm.Value {
	ci := vm.NewMap()
	ci.MapSet("provider", directVal(obs, "magus.ci.provider", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) == 0 || !args[0].IsMap() {
			return vm.Null, fmt.Errorf(`magus\ci.provider: expected an imported spell handle`)
		}
		nv, ok := args[0].MapGet("name")
		if !ok || !nv.IsString() || nv.AsString() == "" {
			return vm.Null, fmt.Errorf(`magus\ci.provider: argument is not a spell handle (no name)`)
		}
		SetCIProvider(nv.AsString())
		return vm.Null, nil
	}))
	return ci
}

// buildReview assembles magus\review for a magusfile. provider() wires an imported spell as
// the place this workspace's changes are discussed:
//
//	import "spells/github" as github
//	magus\review.provider(github)
//
// One function, deliberately. Everything else a review needs (opening one, reading its
// threads, publishing drafts, replying) is a reserved name ON the spell (see spells/review.go),
// not a member here. A magusfile says WHERE reviews live; it does not conduct one.
//
// Wiring none is the ordinary state and never an error: the workspace reviews locally, and
// nothing in the diff view changes.
func buildReview(_ context.Context, obs buzz.DirectObserver) vm.Value {
	review := vm.NewMap()
	review.MapSet("provider", directVal(obs, "magus.review.provider", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) == 0 || !args[0].IsMap() {
			return vm.Null, fmt.Errorf(`magus\review.provider: expected an imported spell handle`)
		}
		nv, ok := args[0].MapGet("name")
		if !ok || !nv.IsString() || nv.AsString() == "" {
			return vm.Null, fmt.Errorf(`magus\review.provider: argument is not a spell handle (no name)`)
		}
		SetReviewProvider(nv.AsString())
		return vm.Null, nil
	}))
	return review
}

// buildLifecycle assembles magus\lifecycle for a magusfile. provider() wires an imported
// spell as the one place this workspace learns when its tools' release cycles end:
//
//	import "spells/endoflife-date" as eol
//	magus\lifecycle.provider(eol)
//
// The spell exports list_lifecycles (see spells/lifecycle.go), which lifecycle_provider.go
// runs. ONE per workspace, recorded on the per-Open registry like cache.remote, because
// Tool.Lifecycle is one vocabulary and a second provider would read "go" as a different
// product. Wiring none is the ordinary state, as for review: the lifecycle columns of
// `magus describe tools` read "-".
func buildLifecycle(ctx context.Context, obs buzz.DirectObserver) vm.Value {
	lifecycle := vm.NewMap()
	lifecycle.MapSet("provider", directVal(obs, "magus.lifecycle.provider", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) == 0 || !args[0].IsMap() {
			return vm.Null, fmt.Errorf(`magus\lifecycle.provider: expected an imported spell handle`)
		}
		nv, ok := args[0].MapGet("name")
		if !ok || !nv.IsString() || nv.AsString() == "" {
			return vm.Null, fmt.Errorf(`magus\lifecycle.provider: argument is not a spell handle (no name)`)
		}
		if reg := workspace.WorkspaceRegistryFromContext(ctx); reg != nil {
			if err := reg.SetLifecycleProvider(nv.AsString()); err != nil {
				return vm.Null, fmt.Errorf(`magus\lifecycle.provider: %w`, err)
			}
		}
		return vm.Null, nil
	}))
	return lifecycle
}

// buildSecret assembles magus\secret for a magusfile. provider() wires an imported
// spell as this workspace's secret backend; read() reads one credential through it:
//
//	import "spells/onepassword" as secrets
//	magus\secret.provider(secrets)
//	final token = magus\secret.read("DOCKERHUB_TOKEN")
//
// read(), NOT resolve(): `resolve` is a hard keyword in the Buzz lexer, so member access
// on it cannot parse. Do not "fix" this back.
//
// read() is the ONLY way a value becomes known-secret: redaction keys off having been
// read here, not off the reference looking credential-shaped. Reading the same variable
// with os\env gets a plain string magus has no reason to protect: the documented seam,
// not a gap.
func buildSecret(runCtx context.Context, obs buzz.DirectObserver) vm.Value {
	// selected is the resolver provider() derived for this evaluation's own later reads.
	// Nil until provider() runs; read() then uses the run's resolver as given.
	var selected atomic.Pointer[secrets.Resolver]
	resolver := func() *secrets.Resolver {
		if r := selected.Load(); r != nil {
			return r
		}
		return secrets.ResolverFromContext(runCtx)
	}
	secretObj := vm.NewMap()
	secretObj.MapSet("provider", directVal(obs, "magus.secret.provider", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) == 0 || !args[0].IsMap() {
			return vm.Null, fmt.Errorf(`magus\secret.provider: expected an imported spell handle`)
		}
		nv, ok := args[0].MapGet("name")
		if !ok || !nv.IsString() || nv.AsString() == "" {
			return vm.Null, fmt.Errorf(`magus\secret.provider: argument is not a spell handle (no name)`)
		}
		// The selection is recorded in the evaluation's choices, the same way buildCache
		// records its backend, and the code opening the workspace derives the resolver
		// every later run reads through. This evaluation's own reads go through the
		// resolver derived here.
		//
		// ERRORS when there is no resolver rather than no-opping. A silently dropped
		// selection means the run falls back to the built-in environment provider: the
		// magusfile asked for 1Password and got whatever $VAR happened to hold. That is
		// the wrong-credential failure resolvedKey is provider-keyed to prevent, arriving
		// through a different door, and it would be invisible.
		r := secrets.ResolverFromContext(runCtx)
		if r == nil {
			return vm.Null, fmt.Errorf(`magus\secret.provider: no secret resolver on this run`)
		}
		if err := interp.RecordSecretProvider(runCtx, nv.AsString()); err != nil {
			return vm.Null, err
		}
		selected.Store(r.WithProvider(nv.AsString()))
		return vm.Null, nil
	}))
	secretObj.MapSet("read", directVal(obs, "magus.secret.read", func(ctx context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) == 0 || !args[0].IsString() || args[0].AsString() == "" {
			return vm.Null, fmt.Errorf(`magus\secret.read: expected a non-empty reference string`)
		}
		// Resolver from the RUN context captured at construction (runCtx); cancellation
		// from the per-call one (ctx). The VM supplies its own ctx per call, carrying
		// neither the run's resolver nor its provider selection.
		//
		// The per-call context holds the conventional name deliberately: a future edit
		// that reaches for `ctx` gets the live, cancellable one, which is the safe
		// default. Reaching for it to find the resolver fails loudly rather than
		// resolving against nothing.
		ref := args[0].AsString()
		r := resolver()
		if r == nil {
			return vm.Null, fmt.Errorf(`magus\secret.read: no secret resolver on this run`)
		}
		v, err := r.Read(ctx, ref)
		if err != nil {
			return vm.Null, err
		}
		// Audited HERE rather than inside secrets.Resolver.Read, for two reasons. The
		// engine reason: libs/secrets knows nothing of magus's journal, and must not.
		// The better reason: this binding IS the
		// boundary worth auditing: it is the one place a magusfile reaches for a
		// credential, which is the act an audit trail exists to record.
		//
		// The reference and the provider, NEVER the value, and that is a discipline here,
		// not a mechanism. Emit redacts with the resolver on the context it is
		// given, and this is the per-call context, which carries none. Do not add a value
		// to this Text expecting something downstream to catch it.
		if project, target, ok := recorder.StepFromContext(ctx); ok {
			via := r.ProviderName()
			if via == "" {
				via = "built-in environment provider"
			}
			recorder.Emit(ctx, journal.Secret{
				Project: project, Target: target,
				Text: fmt.Sprintf("read secret %q via %s", ref, via),
			})
		}
		// Reveal where the credential crosses into a magusfile string. From here it is an
		// ordinary Buzz str with only redact-at-write behind it, which is the documented
		// seam: magus\secret.grant is the call that avoids this crossing entirely.
		return vm.StringValue(v.Reveal()), nil
	}))
	// endpoint() is what a grant is FOR. It returns a loopback base URL a CHILD can
	// be pointed at, so a tool magus shells out to gets the credential attached without
	// ever holding it. The magusfile decides which env var carries it
	// (ctx.with_env({"OPENAI_BASE_URL": magus\secret.endpoint(g)})) rather than magus
	// setting one, because a tool with no base-URL knob should fail where you can see
	// it, not silently talk to the real endpoint unauthenticated.
	//
	// Binding a socket resolves nothing either: the provider is invoked on the first
	// request the child actually sends through it.
	secretObj.MapSet("endpoint", directVal(obs, "magus.secret.endpoint", func(ctx context.Context, args []vm.Value) (vm.Value, error) {
		g, err := secretGrantArg("endpoint", args)
		if err != nil {
			return vm.Null, err
		}
		// The run's resolver and provider selection, as read() takes them; the per-call ctx
		// carries neither.
		r := resolver()
		if r == nil {
			return vm.Null, fmt.Errorf(`magus\secret.endpoint: no secret resolver on this run`)
		}
		// The per-call ctx; see grant() above for why the captured one is stale. It is
		// also the correct LIFETIME: a target's dispatch context is cancelled when the
		// run ends, not when this call returns, so the forwarder outlives the magusfile
		// asking for its URL and dies with the run that asked.
		//
		// Scoped to the run's invocation id, so the token authorizes nothing in another
		// run. Preload (where a magusfile's TOP LEVEL is evaluated, and which `magus ls`,
		// `describe` and `graph` reach) has none, and an endpoint opened there would bind
		// a forwarder for the whole process life, so it is refused here by name.
		run := recorder.InvocationIDFromContext(ctx)
		if run == "" {
			return vm.Null, fmt.Errorf(`magus\secret.endpoint: secret grant %q: an endpoint belongs to a run, and this call is outside one, open it inside a target body rather than at the magusfile's top level, where it would outlive every run that could use it`, g.Ref)
		}
		url, err := r.OpenEndpoint(ctx, run, g)
		if err != nil {
			return vm.Null, fmt.Errorf(`magus\secret.endpoint: %w`, err)
		}
		if project, target, ok := recorder.StepFromContext(ctx); ok {
			recorder.Emit(ctx, journal.Secret{
				Project: project, Target: target,
				Text: fmt.Sprintf("opened a local endpoint for %s carrying secret %q", g.Host, g.Ref),
			})
		}
		recordCredentialGrant(ctx, g, "secret.endpoint")
		return vm.StringValue(url), nil
	}))
	return secretObj
}

// recordCredentialGrant writes the governance half of a credential declaration to the
// activity trail: a run made this credential reachable at this destination.
//
// The journal already records the same act, and the two are not redundant. The journal
// answers "what did this build do" and is read per invocation; the trail answers "who
// did what against this server" and is what the console's activity view shows. When an
// AGENT triggers a run that makes a credential spendable, this is the event that
// connects the tool call to its consequence; without it the activity log shows the
// call and not what it unlocked.
//
// The REFERENCE, host and header only. The value is not resolved at declaration time
// and must not be resolved in order to log it: that would undo the laziness the whole
// interaction policy rests on, and put a credential one formatting mistake from a
// durable append-only file.
func recordCredentialGrant(ctx context.Context, g secrets.Grant, action string) {
	base := recorder.BaseFromContext(ctx)
	if base == "" {
		return
	}
	// Append stamps the origin from ctx: an MCP client that triggered this run is its Host;
	// any other run is recorded with the entry point and OS account alone.
	var userAgent string
	if o, ok := origin.FromContext(ctx); ok {
		userAgent = o.UserAgent
	}
	recorder.AppendCall(ctx, base, journal.Call{
		Time:      time.Now(),
		Kind:      journal.CallKindCredentialGrant,
		UserAgent: userAgent,
		Name:      action,
		Outcome:   journal.OutcomeOK,
		Preview:   fmt.Sprintf("%s -> %s (%s)", g.Ref, g.Host, g.Header),
	})
}

// secretGrantArg reads a secret-grant object out of a namespace call's arguments.
// Shared by grant() and endpoint() so the two cannot disagree about what a grant looks
// like or word the same mistake differently.
//
// The magusfile DECLARES the object; magus does not export one. A type in a host
// module's generated declarations can be annotated but not constructed, so exporting a
// `magus\SecretGrant` would name something an author could not build, which an
// earlier version of this error message told them to write.
//
// A present-but-wrong-typed field is distinguished from an absent one. Reporting
// `host = 42` as "host is required" pointed at the wrong mistake, and `prefix = 42`
// was worse than misleading: Normalize never inspects prefix, so it silently became ""
// and the credential went out with no "Bearer " in front of it.
func secretGrantArg(method string, args []vm.Value) (secrets.Grant, error) {
	// MapView, not IsMap. A magusfile and a spell both declare `object SecretGrant {...}`
	// and pass an INSTANCE, which is tagObject and NOT tagMap, so an IsMap check rejected
	// the documented spelling outright. Nothing caught it because every test built the Go
	// struct directly instead of going through Buzz; magus's own GitHub Actions cache
	// spell was the first caller to use the API as written. MapView accepts a map and
	// an object instance both, which is what this always meant to take.
	// Length first: indexing args[0] to build the view before checking it exists
	// panics on a no-argument call instead of reporting the error below.
	if len(args) == 0 {
		return secrets.Grant{}, fmt.Errorf(`magus\secret.%s: expected an object with ref/host/header/prefix fields, such as SecretGrant{ ref = "...", host = "api.example.com", header = "Authorization", prefix = "Bearer " } declared in your magusfile`, method)
	}
	fields, viewOK := args[0].MapView()
	if !viewOK {
		return secrets.Grant{}, fmt.Errorf(`magus\secret.%s: expected an object with ref/host/header/prefix fields, such as SecretGrant{ ref = "...", host = "api.example.com", header = "Authorization", prefix = "Bearer " } declared in your magusfile`, method)
	}
	var bad error
	field := func(name string) string {
		v, ok := fields.MapGet(name)
		if !ok {
			return ""
		}
		if !v.IsString() {
			if bad == nil {
				bad = fmt.Errorf(`magus\secret.%s: field %q must be a str`, method, name)
			}
			return ""
		}
		return v.AsString()
	}
	g := secrets.Grant{
		Ref:    field("ref"),
		Host:   field("host"),
		Header: field("header"),
		Prefix: field("prefix"),
	}
	if bad != nil {
		return secrets.Grant{}, bad
	}
	g, err := g.Normalize()
	if err != nil {
		// Normalize refuses only with a *secrets.GrantError; magus gives every one MGS1027.
		return secrets.Grant{}, fmt.Errorf(`magus\secret.%s: %w`, method, types.WrapDiagnostic(types.SecretGrantInvalid, err, "%s", err.Error()))
	}
	return g, nil
}

// dispatchBuzzExternal runs the cross-project target an external handle names,
// through the run's CrossDispatch coordinator (run-once + cross-project cycle
// detection). externalProjectPath resolves the project, so the graph edge and
// the dispatch agree. A ..-escape or absolute path is rejected.
// The dep's canonical dir
// comes from the workspace, keeping the coordinator's run-once/cycle key canonical.
// It yields the caller's concurrency slot for the duration (the remote run needs
// slots of its own), mirroring buzzDispatchViaPool. No-op when no coordinator/
// workspace is in ctx (describe/parse), so the handle stays graph-only.
func dispatchBuzzExternal(ctx context.Context, ref externalTarget) error {
	if interp.CrossDispatchFromContext(ctx) == nil {
		return nil
	}
	lim := cache.LimiterFromContext(ctx)
	return cache.LendMachineClaim(ctx, func(ctx context.Context) error {
		return proc.RunChildSync(ctx, lim, func() error {
			return crossDispatch(budget.WithoutSlotHeld(ctx), ref)
		})
	})
}

// crossDispatch runs ref through the run's CrossDispatch on ctx as given: the
// caller has already lent its claim and yielded its slot.
func crossDispatch(ctx context.Context, ref externalTarget) error {
	cd := interp.CrossDispatchFromContext(ctx)
	if cd == nil {
		return nil
	}
	depPath, ok, err := externalProjectPath(ctx, ref)
	if err != nil || !ok {
		return err
	}
	ws := types.WorkspaceFromContext(ctx)
	dep := ws.Get(depPath)
	if dep == nil {
		return fmt.Errorf("cross-project dependency: unknown project %q", depPath)
	}
	// The real normalizer, not ToLower. Today's only producer of a cross ref already
	// normalized it, so the two agree by luck; a producer that hands over a raw name
	// would get goBuild -> gobuild here and dispatch a target that does not exist.
	return cd.Dispatch(ctx, dep, types.Normalize(ref.Target))
}

// buildBuzzNeeds returns ctx.needs(...). Every argument is a target function, never
// a string: ctx.glob turns a pattern into handles. All members of one call run
// together and every failure is reported. A call naming no target raises.
func buildBuzzNeeds(targets map[string]vm.Callable, exports map[string]vm.Value, ext *externalHandles) func(context.Context, []vm.Value) (vm.Value, error) {
	return func(callCtx context.Context, args []vm.Value) (vm.Value, error) {
		if rec := types.StepLogFromContext(callCtx); rec != nil {
			return vm.Null, recordBuzzNeeds(callCtx, rec, targets, exports, ext, args)
		}
		var names []string
		var externals []externalTarget
		// Collected, not dispatched: every member runs in the one request below, so a
		// failing cross-project member cannot stop the members after it.
		err := eachNeed(targets, exports, ext, args,
			func(name string) { names = append(names, name) },
			func(ref externalTarget) error {
				externals = append(externals, ref)
				return nil
			})
		if err != nil {
			return vm.Null, err
		}
		// The same silent no-op ctx.glob refuses, reached by an empty list or no argument.
		if len(names) == 0 && len(externals) == 0 {
			return vm.Null, errors.New("ctx.needs: names no target, pass a target function, a project import member, or a ctx.glob(...) that matches one")
		}
		// Park instead of blocking, WHEN a driver is there to resume us. What that buys
		// is the ceiling: a blocking wait runs under the body's deadline, so a declared
		// timeout ends up measuring the queue rather than the target. See
		// interp.runTargetBody.
		//
		// The names ride a side channel rather than the suspend value, because the
		// suspend value is what the call EVALUATES to: handing them back would make
		// `final x = ctx.needs(format)` read the scheduler's internals, permanently.
		// ctx.needs returns void, and suspending must not change that.
		if w := types.DependencyWaitFromContext(callCtx); w != nil {
			// The request carries its own CLOSURE, not just the names: the driver lives
			// in internal/interp, which this package imports, so it cannot call back
			// here. Handing it something it can simply invoke keeps the dependency
			// pointing one way, and DependencyWait.Do times it without this site having
			// to remember to.
			//
			// The marker matches the inline branch below. The driver throws this error
			// at this call; uncaught, it is the body's, and the reporter reads the marker to tell a dependent
			// restating its dependency's failure from a target failing on its own.
			w.Request(func(runCtx context.Context) error {
				if err := runBuzzDependencies(runCtx, targets, names, externals); err != nil {
					return fmt.Errorf("ctx.needs: %w", err)
				}
				return nil
			})
			return vm.Null, vm.Suspend(vm.Null)
		}
		// Nothing driving this body: run them here and book the time by hand. A body
		// reached through a path that does not drive fibers must still get its
		// dependencies, and silently skipping them would be the worst failure this
		// change could cause.
		started := time.Now()
		err = runBuzzDependencies(callCtx, targets, names, externals)
		types.DependencyWaitFromContext(callCtx).Add(time.Since(started))
		if err != nil {
			return vm.Null, fmt.Errorf("ctx.needs: %w", err)
		}
		return vm.Null, nil
	}
}

// resolveTargetFun maps a function value passed to ctx.needs to its canonical
// target key. The declared name (vm.Value.FunName) is run through the same
// normalizer targetMap registration uses, so a handle gets the same
// many-spellings forgiveness as the CLI. When the session's export registry is
// available, the passed value must BE the exported function (value identity),
// so a local helper that merely shares a target's normalized name cannot
// silently stand in for it.
func resolveTargetFun(targets map[string]vm.Callable, exports map[string]vm.Value, arg vm.Value) (string, error) {
	name := arg.FunName()
	// The chunk compiler names an anonymous closure "<fun>"; a Go DirectValue can
	// legitimately carry an empty name too.
	if name == "" || name == "<fun>" {
		return "", fmt.Errorf("anonymous function is not a target, pass an exported target function")
	}
	key := types.Normalize(name)
	if _, ok := targets[key]; !ok {
		return "", fmt.Errorf("function %q does not name an exported target", name)
	}
	if exports != nil {
		exp, ok := exports[key]
		if !ok || !exp.Equal(arg) {
			return "", fmt.Errorf("function %q matches target name %q but is not the exported target function", name, key)
		}
	}
	return key, nil
}

// buildBuzzUses implements `ctx.uses(&resource(), fun() > void { ... })`: the body runs
// between a resource fiber's acquire half and its release half, and the release ALWAYS
// runs.
//
// Named to sit beside ctx.needs, the same sentence about the target: this target NEEDS
// format, this target USES a worktree. Third person like every predicate on this
// context, and effectful like needs, which dispatches targets and blocks on them.
//
// NOT the `with` prefix, which here means DERIVES A VALUE (withEnv, withCwd, after
// context.WithValue). NOT the participle `using`: every neighbor is a finite verb with
// ctx as its subject, so a participle reads as an adjective modifying ctx. C#'s `using`
// earns that form by being a statement keyword with no subject; a member has one.
//
// The resource is an ordinary Buzz fiber written acquire / yield / release:
//
//	fun worktree() > void *> void {
//	    lock\take("worktree");
//	    yield;                    // the body runs here
//	    lock\drop("worktree");
//	}
//
// Buzz cannot express that guarantee on its own. Its `foreach` ABANDONS a fiber when the
// body breaks or throws, so the release half never runs (MEASURED; pinned by
// TestForeachAbandonsAFiberWhenTheBodyThrows in gopherbuzz). Driving the fiber from the
// host instead puts the finalizer in a Go defer, which fires on the throw path too. That
// is Python's generator close() without a Buzz keyword for it, and it needed no change to
// the language: gopherbuzz only had to EXPORT the drivers `resume` and `resolve` already
// bind to.
//
// Why a fiber rather than a host-owned body form: the fiber is what makes the resource
// set OPEN. A magusfile can define its own scoped resource and get the same guarantee,
// instead of being limited to the ones magus happens to bind.
func buildBuzzUses(sess *buzz.Session) func(context.Context, []vm.Value) (vm.Value, error) {
	return func(ctx context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) != 2 {
			return vm.Null, fmt.Errorf(`ctx.uses: requires a resource fiber and a body, as ctx.uses(&worktree(), fun() > void { ... })`)
		}
		resource, body := args[0], args[1]
		if !vm.IsFiber(resource) {
			return vm.Null, fmt.Errorf("ctx.uses: the resource must be a fiber (&resource()), not %s: a plain call cannot be released after the body", resource.Kind())
		}
		if !body.IsFun() {
			return vm.Null, fmt.Errorf("ctx.uses: the second argument is the body to run, and it must be a function")
		}
		if sess == nil {
			// TargetContextKeys builds the context with no session purely to
			// enumerate member names; nothing runs a body on that path.
			return vm.Null, nil
		}
		// Acquire: run the resource to its yield. Taken BEFORE the defer is armed
		// only in the sense that a fiber which fails its acquire half has nothing
		// to release; ResolveFiber is idempotent, so arming it first is harmless
		// and covers a fiber that threw partway through acquiring.
		//
		// WithoutCancel, and this is the whole point of the region: ResolveFiber
		// checks ctx.Err() before it runs anything, so finalizing on the cancelled
		// context skips the release half on exactly the path that most needs it. A
		// Ctrl-C would leak whatever the resource holds. Pinned by
		// TestHostDrivenFiberFinalizesUnderCancellationOnlyWithoutCancel.
		//
		// The release therefore runs after cancellation. It must stay short and
		// non-blocking for that reason: this is error-path cleanup, not a second
		// chance to do work the run was just told to stop doing.
		defer func() { _, _ = sess.ResolveFiber(context.WithoutCancel(ctx), resource) }()
		if _, err := sess.ResumeFiber(ctx, resource); err != nil {
			return vm.Null, err
		}
		return sess.CallValue(ctx, body, nil)
	}
}

// buildBuzzGlob returns ctx.glob(...), the pattern resolver that FEEDS
// ctx.needs. Each argument is a glob pattern string matched against the project's
// target names (matchBuzzTargets semantics: "*" wildcards, and a pattern without "*"
// matches as "-<pattern>" suffix shorthand); it RETURNS the list of matching target
// function handles, so ctx.needs(ctx.glob("*-generate")) depends on every
// matching target. glob is the ONE place a pattern (a string) enters the dependency
// declarations: it turns a name query into handles, keeping ctx.needs monomorphic; it
// only ever receives target functions.
//
// Patterns that yield no handle raise, naming the patterns. An empty list let
// ctx.needs(ctx.glob(...)) succeed having run nothing, so a typo or a pattern aimed at a
// spell op (which carries no handle here) left the dependent reading stale work with no
// signal at all.
func buildBuzzGlob(targets map[string]vm.Callable, exports map[string]vm.Value) func(context.Context, []vm.Value) (vm.Value, error) {
	return func(_ context.Context, args []vm.Value) (vm.Value, error) {
		var patterns []string
		for _, arg := range args {
			if !arg.IsString() {
				return vm.Null, fmt.Errorf("ctx.glob: each argument must be a glob pattern string")
			}
			patterns = append(patterns, arg.AsString())
		}
		if len(patterns) == 0 {
			return vm.Null, fmt.Errorf("ctx.glob: requires at least one glob pattern")
		}
		matched, err := matchBuzzTargets(targets, patterns)
		if err != nil {
			return vm.Null, fmt.Errorf("ctx.glob: %w", err)
		}
		var handles []vm.Value
		for _, name := range matched {
			if h, ok := exports[name]; ok {
				handles = append(handles, h)
			}
		}
		if len(handles) == 0 {
			return vm.Null, globMatchedNothing(exports, patterns)
		}
		return vm.ListValue(handles), nil
	}
}

// globMatchedNothing is the error for patterns that resolved to no target handle. A bare
// word that IS a target's name gets the one hint that fixes it: suffix shorthand never
// matches the bare name, so that target is needed by passing its function.
func globMatchedNothing(exports map[string]vm.Value, patterns []string) error {
	quoted := make([]string, len(patterns))
	for i, p := range patterns {
		quoted[i] = strconv.Quote(p)
	}
	msg := fmt.Sprintf("ctx.glob: %s matches no exported target of this project", strings.Join(quoted, ", "))
	for _, p := range patterns {
		if strings.ContainsAny(p, "*!") {
			continue
		}
		if fn, ok := exports[types.Normalize(p)]; ok {
			return fmt.Errorf("%s, a pattern without \"*\" means every target ending in \"-%s\", never %q itself, so pass the function: ctx.needs(%s)",
				msg, p, p, fn.FunName())
		}
	}
	return errors.New(msg)
}

// runBuzzDependencies runs every member of one ctx.needs call together and returns
// every gating failure joined, unprefixed. No member's failure stops another.
// An advisory member's failure is logged, not returned: only a composed target
// can read that policy.
func runBuzzDependencies(callCtx context.Context, targets map[string]vm.Callable, names []string, externals []externalTarget) error {
	if len(names) == 0 && len(externals) == 0 {
		return nil
	}
	// The time this takes is the CALLING body's dependency time, and it is booked by
	// whoever invoked this, not here: DependencyWait.Do for a parked body, and the
	// inline branch of ctx.needs for a body nothing is driving. Timing it here too
	// would count every dependency twice.
	// These are dependencies (ctx.needs), so a service op among them is supervised
	// in the background rather than blocked on (see runCommand). The directly-run
	// target is dispatched without this marker, so it still foregrounds.
	callCtx = service.WithSupervision(callCtx)
	// `--` args belong to the target the USER named, not to whatever that target
	// pulls in. They ride the context, and runBuzzCommand hands them to any op that
	// declared no explicit args, so without this every dependency got them too:
	// `magus run test <p> -- -run TestX` reached the format dependency, and gofmt
	// tried to lstat "-run" and "TestX" as paths. That made the documented way to
	// narrow a run unusable on any target with a ctx.needs, which is most of them.
	callCtx = project.WithExtraArgs(callCtx, nil)
	names = dedupStrings(names)
	advisory := advisoryMembers(callCtx, names)
	gating := names
	if len(advisory) > 0 {
		gating = make([]string, 0, len(names))
		for _, name := range names {
			if _, ok := advisory[name]; !ok {
				gating = append(gating, name)
			}
		}
	}
	externals = dedupExternals(externals)
	return cache.LendMachineClaim(callCtx, func(ctx context.Context) error {
		if !pooled(ctx) {
			return runNeedMembersInOrder(ctx, targets, gating, advisory, externals)
		}
		// Each member below would yield ctx's slot. Yield it once for them all:
		// two members yielding one slot release it twice.
		return proc.RunChildSync(ctx, cache.LimiterFromContext(ctx), func() error {
			return runNeedMembers(budget.WithoutSlotHeld(ctx), targets, gating, advisory, externals)
		})
	})
}

// runNeedMembers dispatches the gating members, each advisory member and each
// cross-project member at once and waits for all of them. The caller has lent
// its machine claim and yielded its slot.
func runNeedMembers(ctx context.Context, targets map[string]vm.Callable, gating []string, advisory map[string]string, externals []externalTarget) error {
	errs := make([]error, 1+len(externals))
	var wg sync.WaitGroup
	if len(gating) > 0 {
		wg.Go(func() {
			errs[0] = recoverMember(strings.Join(gating, ", "), func() error { return awaitBuzzTargets(ctx, targets, gating) })
		})
	}
	for i, ref := range externals {
		wg.Go(func() {
			errs[1+i] = recoverMember(fmt.Sprintf("%s:%s", ref.Project, ref.Target), func() error { return crossDispatch(ctx, ref) })
		})
	}
	for name, reason := range advisory {
		wg.Go(func() { runAdvisoryMember(ctx, targets, name, reason) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

// runNeedMembersInOrder runs every member on the calling goroutine, one after
// another. With no pool every target is a callable of the one VM running the
// caller, and a VM runs one call at a time.
func runNeedMembersInOrder(ctx context.Context, targets map[string]vm.Callable, gating []string, advisory map[string]string, externals []externalTarget) error {
	errs := make([]error, 0, 1+len(externals))
	errs = append(errs, awaitBuzzTargets(ctx, targets, gating))
	for _, ref := range externals {
		errs = append(errs, dispatchBuzzExternal(ctx, ref))
	}
	for _, name := range slices.Sorted(maps.Keys(advisory)) {
		runAdvisoryMember(ctx, targets, name, advisory[name])
	}
	return errors.Join(errs...)
}

// runAdvisoryMember runs one advisory member in its own dispatch, so the
// warning names the one member that failed. Its failure is never returned.
func runAdvisoryMember(ctx context.Context, targets map[string]vm.Callable, name, reason string) {
	err := recoverMember(name, func() error { return awaitBuzzTargets(ctx, targets, []string{name}) })
	if err == nil {
		return
	}
	// The member's own failure is already on the console; this says once why
	// the composite carries on.
	slog.With(attr.Component("magus")).WarnContext(ctx, "advisory target failed; the composite carries on",
		slog.String("target", name), slog.String("reason", reason))
}

// recoverMember runs fn, the dispatch of the members named what, and returns
// a panic in it as an error. A member goroutine has no VM above it to recover
// one, so a panic left there would end the process.
func recoverMember(what string, fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%s panicked: %v", what, r)
		}
	}()
	return fn()
}

// dedupExternals drops repeated refs, keeping first-seen order.
func dedupExternals(refs []externalTarget) []externalTarget {
	seen := make(map[externalTarget]struct{}, len(refs))
	out := refs[:0:0]
	for _, ref := range refs {
		if _, ok := seen[ref]; ok {
			continue
		}
		seen[ref] = struct{}{}
		out = append(out, ref)
	}
	return out
}

// advisoryMembers maps those of names the calling project declared `advisory` to the
// reason it gave. Nil when the caller's project cannot be resolved, which is the bare
// `magus buzz` script case: no magusfile, no policy, every member gates.
func advisoryMembers(ctx context.Context, names []string) map[string]string {
	p := callerProject(ctx)
	if p == nil {
		return nil
	}
	var out map[string]string
	for _, name := range names {
		pol, ok := p.TargetPolicies[name]
		if !ok || !pol.Advisory {
			continue
		}
		if out == nil {
			out = make(map[string]string, 1)
		}
		out[name] = pol.AdvisoryReason
	}
	return out
}

// callerProject is the project whose magusfile is running, or nil outside a workspace:
// a bare `magus buzz` script has no magusfile and no policy.
func callerProject(ctx context.Context) *types.Project {
	ws := types.WorkspaceFromContext(ctx)
	src := interp.SourceFromContext(ctx)
	if ws == nil || src == nil {
		return nil
	}
	rel, err := filepath.Rel(ws.Root(), src.Dir)
	if err != nil {
		return nil
	}
	return ws.Get(filepath.ToSlash(rel))
}

// awaitBuzzTargets runs names through the Buzz VM pool when one is in ctx (parallel,
// TargetRuns-deduped), else one after another. Either way every name runs and the
// failures come back joined.
func awaitBuzzTargets(callCtx context.Context, targets map[string]vm.Callable, names []string) error {
	if pooled(callCtx) {
		src := interp.SourceFromContext(callCtx)
		p := buzz.PoolRegistryFromContext(callCtx).Get(src.Dir+"\x00buzz", interp.NewBuzzWorkerFunc(src))
		return p.Dispatch(callCtx, names, buzz.AncestorsFromContext(callCtx))
	}
	var errs []error
	for _, name := range names {
		fn, ok := targets[name]
		if !ok {
			errs = append(errs, types.DiagnosticErrorf(types.UnknownTarget, "unknown target %q", name))
			continue
		}
		if fn == nil {
			continue
		}
		if _, err := fn(callCtx, nil); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// pooled reports whether ctx runs same-project members through a Buzz VM pool.
func pooled(ctx context.Context) bool {
	return interp.SourceFromContext(ctx) != nil && buzz.PoolRegistryFromContext(ctx) != nil
}

// matchBuzzTargets matches registered Buzz target names against ctx.glob's patterns
// (suffix shorthand, "*" globs, and "!" negation). types.MatchTargetPatterns owns the
// semantics so this dispatch set, the dry-run tracer's, and describe's static edge set
// cannot drift apart.
func matchBuzzTargets(targets map[string]vm.Callable, patterns []string) ([]string, error) {
	names := make([]string, 0, len(targets))
	for name := range targets {
		names = append(names, name)
	}
	return types.MatchTargetPatterns(names, patterns)
}

// ctxMarker identifies a value as a magus.Context, base or derived. An op call needs
// to tell a leading context from a leading opts table, and with a map-based value model
// and no protocol conformance in gopherbuzz on this base there is no type to ask. Not
// part of the authored API; it disappears when the context becomes a real type.
const ctxMarker = "__magus_context"

// execRefusedMembers are the ctx members a magus\Exec answers with a refusal rather
// than a no-op, so ctx.withEnv({...}).readsFiles("x") fails loudly instead of
// declaring nothing. Named rather than written inline at its one use because it is
// one of three places that enumerate this context's members independently (the other
// two being buildTargetContext itself and the dry host's buildContext), and a name is
// what lets a test hold them against each other.
//
// MEMBERS, not decls: `uses` runs a body rather than declaring anything, and it is
// refused here for the same reason the declarations are. An Exec carries execution
// overrides, so a region scoped to one would hold a resource for a run it does not own.
var execRefusedMembers = []string{"needs", "glob", "readsFiles", "writesFiles", "envInputs", "observes", "hasCharm", "narrowed", "slots", "uses", "permitted"}

// removedFootprintMembers maps each removed ctx member to the call that replaces it. They
// stay bound so a call raises that name rather than "null is not callable".
var removedFootprintMembers = map[string]string{
	"inputs":                "ctx.readsFiles([...])",
	"outputs":               "ctx.writesFiles([...])",
	"updates":               "ctx.writesFiles([...], editsExistingSource: true)",
	"modifiesExistingFiles": "ctx.writesFiles([...], editsExistingSource: true)",
}

// TargetContextKeys returns the member names bound on the magus\Context a target
// receives, and ExecRefusedKeys those a magus\Exec refuses. Same role as
// MagusModuleKeys, for a different set of members: nothing but a test connects the enumerations
// above to the dry-run host's copy, so a declaration added to one and forgotten in
// another is silent until someone's body stops tracing.
func TargetContextKeys() []string { return buildTargetContext(nil, nil, nil, nil, nil).MapKeys() }

// ExecRefusedKeys returns the ctx members a magus\Exec derivation refuses. It carries the
// same caveat as [TargetContextKeys]: execRefusedMembers is one of three independent
// enumerations of this context's members, and nothing but a test holds them against each
// other, so a declaration added to buildTargetContext or the dry host's buildContext and
// forgotten here is silent until an Exec quietly accepts what it should refuse.
func ExecRefusedKeys() []string { return slices.Clone(execRefusedMembers) }

// buildTargetContext assembles the shared magus.Context value every target receives
// as its first argument. Its methods are the injected, per-target form of what used to
// be global magus.* declarations: `ctx.needs(format)` binds on the context the function
// received rather than a floating `magus.needs` attributed by lexical position.
//
//   - needs(...) dispatches the named dependencies (a target function, or a
//     ctx.glob(...) list of them) deduped through the pool.
//   - glob(pattern) resolves a pattern to matching target handles, feeding needs.
//   - readsFiles / writesFiles declare the cache footprint, and
//     are no-ops at run time: it is read STATICALLY by describe.Extract (both arms of
//     any branch), so the body is never run to learn it. A non-literal argument is
//     caught there as DynamicIO at load, not here.
//   - envInputs / observes extend that footprint past the tree: an env var whose
//     process value keys the step, and a fact outside the tree entirely.
//   - has_charm(name) returns the live charm state.
//   - narrowed() reports a sized gate running this target with an op narrowed.
//
// The value is stateless, so the session stashes one instance and reuses it for every
// target.
func buildTargetContext(sess *buzz.Session, obs buzz.DirectObserver, targets map[string]vm.Callable, exports map[string]vm.Value, ext *externalHandles) vm.Value {
	c := vm.NewMap()
	c.MapSet("uses", directVal(obs, "ctx.uses", buildBuzzUses(sess)))
	c.MapSet("needs", directVal(obs, "ctx.needs", buildBuzzNeeds(targets, exports, ext)))
	// ctx.glob(...): resolve glob patterns to matching target function handles, the
	// pattern resolver that feeds ctx.needs (ctx.needs(ctx.glob("*-generate"))). It
	// returns handles; ctx.needs dispatches them, so needs stays monomorphic.
	c.MapSet("glob", directVal(obs, "ctx.glob", buildBuzzGlob(targets, exports)))
	// File declarations are read statically by describe.Extract; at run time
	// they do nothing.
	c.MapSet(ctxMarker, vm.BoolValue(true))
	// ctx.withEnv({...}) / ctx.withCwd(".."): a magus\Exec, the EXECUTION-only context,
	// carrying overrides for the op calls made with it:
	// go["go-test"](ctx.withEnv({"CGO_ENABLED": "0"})).
	//
	// Named for WHAT DIFFERS, not the act of making it, following context.WithValue /
	// WithCancel / WithTimeout: at a call site you want to read the change.
	//
	// magus\Exec deliberately carries no declaration methods, so
	// ctx.withEnv({...}).inputs("x") fails loudly instead of silently no-op'ing: the
	// guarantee a checked type would give once gopherbuzz has protocol conformance.
	var execCtx func(env, cwd vm.Value) vm.Value
	// Chainable: ctx.withEnv({...}).withCwd(".."). Each returns a fresh Exec, so a
	// derivation hoisted into a variable is never mutated by a later one.
	derivations := func(env, cwd vm.Value) (withEnv, withCwd vm.Value) {
		withEnv = vm.DirectClosure("ctx.withEnv", buzz.WrapDirect("ctx.withEnv", func(_ context.Context, args []vm.Value) (vm.Value, error) {
			if len(args) == 0 || !args[0].IsMap() {
				return vm.Null, fmt.Errorf("ctx.withEnv: requires a {NAME: value} map")
			}
			return execCtx(args[0], cwd), nil
		}, obs), cwd)
		withCwd = vm.DirectClosure("ctx.withCwd", buzz.WrapDirect("ctx.withCwd", func(_ context.Context, args []vm.Value) (vm.Value, error) {
			if len(args) == 0 || !args[0].IsString() {
				return vm.Null, fmt.Errorf("ctx.withCwd: requires a directory string")
			}
			return execCtx(env, args[0]), nil
		}, obs), env)
		return withEnv, withCwd
	}
	execCtx = func(env, cwd vm.Value) vm.Value {
		e := vm.NewMap()
		e.MapSet(ctxMarker, vm.BoolValue(true))
		if !env.IsNull() {
			e.MapSet("env", env)
		}
		if !cwd.IsNull() {
			e.MapSet("cwd", cwd)
		}
		withEnv, withCwd := derivations(env, cwd)
		e.MapSet("withEnv", withEnv)
		e.MapSet("withCwd", withCwd)
		for _, decl := range execRefusedMembers {
			e.MapSet(decl, directVal(obs, "ctx."+decl, func(_ context.Context, _ []vm.Value) (vm.Value, error) {
				return vm.Null, fmt.Errorf(
					"ctx.%s: magus\\Exec carries execution overrides only, declare on the magus\\Context the target received", decl)
			}))
		}
		return e
	}
	// The base context's derivation pair IS the empty derivation's. Only the pair:
	// the rest of an Exec is the refusal to declare, which the base context must
	// not inherit.
	withEnv, withCwd := derivations(vm.Null, vm.Null)
	c.MapSet("withEnv", withEnv)
	c.MapSet("withCwd", withCwd)
	footprintDecl := func(_ context.Context, _ []vm.Value) (vm.Value, error) { return vm.Null, nil }
	c.MapSet("readsFiles", directVal(obs, "ctx.readsFiles", footprintDecl))
	c.MapSet("writesFiles", directVal(obs, "ctx.writesFiles", footprintDecl))
	for old, replacement := range removedFootprintMembers {
		c.MapSet(old, directVal(obs, "ctx."+old, func(_ context.Context, _ []vm.Value) (vm.Value, error) {
			return vm.Null, fmt.Errorf("ctx.%s was removed, use %s instead", old, replacement)
		}))
	}
	// env names variables whose PROCESS value folds into the key: the counterpart to
	// withEnv, which carries a value written in the magusfile. Declaration only: the
	// static read collects the names, and hashing reads the values.
	// envInputs, not env: "env" is already the key carrying the Exec's actual
	// environment map, which spell dispatch reads back: a declaration under that name
	// silently replaced the environment with a no-op and dropped every withEnv override.
	c.MapSet("envInputs", directVal(obs, "ctx.envInputs", footprintDecl))
	// observes names an EXTERNAL fact the answer depends on but the tree does not
	// contain (a vulnerability feed's id, a remote schema's revision), so a target
	// whose answer moves with the world stays cacheable instead of opting out via
	// skip_cache. Both halves are written in the magusfile and hashed directly, making
	// it withEnv's mechanical twin and its semantic opposite: an override changes what
	// the tool RUNS WITH, an observation changes nothing about execution and only
	// states what the answer depends on.
	//
	// The VALUE is a cheap stamp the magusfile states: a version, a digest, a date.
	// magus stores it, compares it, and never interprets it: an observation that moves
	// is a miss, one that holds still replays. This is observation, not verification,
	// so an expensive probe belongs in the target BODY, where its cost is paid only on
	// a miss. Both arguments must be literals; the key is computed before the body
	// runs, so a computed value could not reach it and is rejected at load.
	c.MapSet("observes", directVal(obs, "ctx.observes", footprintDecl))
	c.MapSet("hasCharm", directVal(obs, "ctx.hasCharm", func(ctx context.Context, args []vm.Value) (vm.Value, error) {
		return vm.BoolValue(types.HasCharm(ctx, argString(args, 0))), nil
	}))
	// ctx.narrowed(): true while a sized gate runs this target with an op narrowed (Go
	// tests to the packages a change reaches), so a check over the whole suite, such as
	// a coverage floor, can stand down rather than judge a part as the whole. A method
	// like hasCharm, since this value is shared by every target and holds no run state.
	c.MapSet("narrowed", directVal(obs, "ctx.narrowed", func(ctx context.Context, _ []vm.Value) (vm.Value, error) {
		return vm.BoolValue(project.Narrowed(ctx)), nil
	}))
	// ctx.slots(): the slots the step's seat grants, read-only, and the value
	// $MAGUS_SLOTS expands to. Outside a seat it raises rather than answer a width
	// nobody granted.
	c.MapSet("slots", directVal(obs, "ctx.slots", func(ctx context.Context, _ []vm.Value) (vm.Value, error) {
		n := budget.SlotsHeld(ctx)
		if n < 1 {
			return vm.Null, fmt.Errorf("ctx.slots: the step holds no seat, so it was granted no slots")
		}
		return vm.IntValue(int64(n)), nil
	}))
	// A count, not a flag: the run result and summary report how many.
	c.MapSet("permitted", directVal(obs, "ctx.permitted", func(ctx context.Context, args []vm.Value) (vm.Value, error) {
		if len(args) == 0 || !args[0].IsInt() || args[0].AsInt() < 1 {
			return vm.Null, fmt.Errorf("ctx.permitted: requires a count of at least 1")
		}
		if !recorder.RecordPermits(ctx, int(args[0].AsInt())) {
			return vm.Null, fmt.Errorf("ctx.permitted: no target is running to record it on")
		}
		return vm.Null, nil
	}))
	return c
}
