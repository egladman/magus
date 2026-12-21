package guard

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
	"mvdan.cc/sh/v3/syntax"

	"github.com/egladman/magus/cmd/magus/gen/flags"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/ward"
	"github.com/egladman/magus/types"
)

// ownModule is the module this guard was compiled from, read off a type rather than
// spelled out so a renamed fork still recognizes its own tree. The types package sits
// directly under the module root.
var ownModule = path.Dir(reflect.TypeFor[types.CommandRequest]().PkgPath())

// goCall is a go command read the way cmd/go reads it: -C in either position it accepts
// (`go -C dir build`, `go build -C dir`), and the argv from the subcommand on with that
// flag removed.
type goCall struct {
	chdir string
	args  []string
}

func readGoCall(c hint.Invocation) (goCall, bool) {
	if c.Name != "go" {
		return goCall{}, false
	}
	valued := valuedGlobalFlags["go"]
	args := c.Args
	var call goCall
	if dir, ok := valuedOperand(valued, args); ok {
		call.chdir, args = dir, args[chdirFlagTokens(args):]
	}
	if len(args) == 0 || !subcommandWord(args[0]) {
		return goCall{}, false
	}
	rest := args[1:]
	if call.chdir == "" {
		if dir, ok := valuedOperand(valued, rest); ok {
			call.chdir, rest = dir, rest[chdirFlagTokens(rest):]
		}
	}
	call.args = append([]string{args[0]}, rest...)
	return call, true
}

// chdirFlagTokens is how many words the -C flag leading args spans.
func chdirFlagTokens(args []string) int {
	if strings.Contains(args[0], "=") {
		return 1
	}
	return 2
}

// buildRoot is the directory the call builds in: its -C resolved against cwd, or cwd.
func (g goCall) buildRoot(cwd string) string {
	switch {
	case g.chdir == "":
		return filepath.Clean(cwd)
	case filepath.IsAbs(g.chdir):
		return filepath.Clean(g.chdir)
	}
	return filepath.Join(cwd, g.chdir)
}

// bootstrapParts splits bootstrapArgv into its one environment prefix and the go command
// after it. The magus package refuses to compile without the experiment the prefix sets,
// and a fresh checkout cannot count on mise to set it; the go-build target sets it for the
// builds it runs. ok is false when ward.BootstrapCommand no longer has that shape, and
// then no line is the bootstrap.
func bootstrapParts() (env string, goArgv []string, ok bool) {
	argv := strings.Fields(ward.BootstrapCommand)
	if len(argv) < 2 || !strings.Contains(argv[0], "=") || argv[1] != "go" {
		return "", nil, false
	}
	return argv[0], argv[1:], true
}

const bootstrapWhy = "it runs the real go-build target (generate steps and stamped link) past a magus cache that cannot key it, while Go's build cache stays on."

// bootstrapsMagus reports bootstrapParts' go command, run in the root it builds. The
// package may be spelled with or without `./` or a trailing slash. Any other argument is
// an ordinary `go run`. freshBootstrap checks the prefix.
func (g goCall) bootstrapsMagus() bool {
	_, goArgv, ok := bootstrapParts()
	if !ok {
		return false
	}
	want := goArgv[1:]
	if len(g.args) != len(want) {
		return false
	}
	for i, a := range g.args {
		if i == 2 {
			a = path.Clean(a)
			if a != "cmd/magus" {
				return false
			}
			continue
		}
		if a != want[i] {
			return false
		}
	}
	return true
}

// linksMagus reports a bare `go build` of cmd/magus, which links a binary without the
// target's generate steps or stamp.
func (g goCall) linksMagus() bool {
	if len(g.args) == 0 || g.args[0] != "build" {
		return false
	}
	return slices.ContainsFunc(g.args[1:], func(a string) bool { return path.Clean(a) == "cmd/magus" })
}

// soleGoCall is the line's call when it is one go command and nothing else: no pipe,
// chain, redirect, wrapper or subshell. Its environment prefix is left to the caller.
func soleGoCall(command string, d Dialect) (*syntax.CallExpr, bool) {
	call, ok := soleCall(command, d)
	if !ok {
		return nil, false
	}
	return call, literalWord(call.Args[0].Parts) == "go"
}

// goExperiment reports a plain GOEXPERIMENT assignment and the value it sets.
func goExperiment(a *syntax.Assign) (string, bool) {
	if a.Name == nil || a.Name.Value != "GOEXPERIMENT" || a.Append || a.Naked || a.Array != nil || a.Index != nil {
		return "", false
	}
	if a.Value == nil {
		return "", true
	}
	return literalWord(a.Value.Parts), true
}

// freshBootstrap reports a line that is ward.BootstrapCommand and nothing else. It is
// the first line on a machine with no magus, so it is the one go command exempted.
func freshBootstrap(command string, d Dialect) bool {
	call, ok := soleGoCall(command, d)
	if !ok || len(call.Assigns) != 1 {
		return false
	}
	v, ok := goExperiment(call.Assigns[0])
	env, _, shaped := bootstrapParts()
	if !ok || !shaped || "GOEXPERIMENT="+v != env {
		return false
	}
	words := literalWords(call.Args)
	g, ok := readGoCall(hint.Invocation{Name: "go", Args: words[1:]})
	return ok && g.bootstrapsMagus()
}

// declaredFallback is the checkout a line builds when it matches a checkout.fallback line
// of workspace, after quote removal, and that checkout holds no magus yet. One leading
// `cd <that checkout> &&` may precede it, and nothing else.
func declaredFallback(workspace, command, cwd string) (string, bool) {
	if workspace == "" {
		return "", false
	}
	cd, got, ok := fallbackWords(command)
	if !ok {
		return "", false
	}
	if cd != "" {
		cwd = resolvedDir(cd, cwd)
	}
	for _, line := range config.CheckoutFallbackAt(workspace) {
		lineCd, declared, ok := fallbackWords(line)
		if !ok || lineCd != "" {
			continue
		}
		checkout, ok := fallbackCheckout(declared, got, cwd)
		if ok && (cd == "" || checkout == cwd) && !hasMagusBinary(checkout) {
			return checkout, true
		}
	}
	return "", false
}

// fallbackWords is the dir of a leading `cd <dir> &&`, "" for none, and the words of
// the call after it. ok is false for a pipe, a redirect, another command or an expansion.
func fallbackWords(line string) (cd string, words []string, ok bool) {
	f, err := parseFile(line, DialectBash)
	if err != nil || len(f.Stmts) != 1 {
		return "", nil, false
	}
	st := f.Stmts[0]
	if bin, chained := st.Cmd.(*syntax.BinaryCmd); chained && plainStmt(st) {
		if bin.Op != syntax.AndStmt {
			return "", nil, false
		}
		cdWords, ok := callWords(bin.X)
		if !ok || len(cdWords) != 2 || cdWords[0] != "cd" {
			return "", nil, false
		}
		cd, st = cdWords[1], bin.Y
	}
	words, ok = callWords(st)
	return cd, words, ok
}

// plainStmt reports a statement with no redirect, negation or job control around it.
func plainStmt(st *syntax.Stmt) bool {
	return !st.Negated && !st.Background && !st.Coprocess && len(st.Redirs) == 0
}

// callWords is st's call as literal words, each assignment ahead of it as one word.
func callWords(st *syntax.Stmt) ([]string, bool) {
	call, ok := st.Cmd.(*syntax.CallExpr)
	if !ok || !plainStmt(st) || len(call.Args) == 0 {
		return nil, false
	}
	words := make([]string, 0, len(call.Assigns)+len(call.Args))
	for _, a := range call.Assigns {
		if a.Name == nil || a.Append || a.Naked || a.Array != nil || a.Index != nil {
			return nil, false
		}
		value := ""
		if a.Value != nil {
			if !literalOnly(a.Value.Parts) {
				return nil, false
			}
			value = literalWord(a.Value.Parts)
		}
		words = append(words, fmt.Sprintf("%s=%s", a.Name.Value, value))
	}
	for _, w := range call.Args {
		if !literalOnly(w.Parts) {
			return nil, false
		}
		words = append(words, literalWord(w.Parts))
	}
	return words, true
}

// resolvedDir is dir read from cwd.
func resolvedDir(dir, cwd string) string {
	if filepath.IsAbs(dir) {
		return filepath.Clean(dir)
	}
	return filepath.Join(cwd, dir)
}

// fallbackCheckout matches got against declared word for word, every {checkout} read as
// one path, and returns that path. A declared line with no {checkout} builds in cwd.
func fallbackCheckout(declared, got []string, cwd string) (string, bool) {
	if len(declared) != len(got) {
		return "", false
	}
	var checkout string
	for i, d := range declared {
		parts := strings.Split(d, "{checkout}")
		if len(parts) == 1 {
			if got[i] != d {
				return "", false
			}
			continue
		}
		quoted := make([]string, len(parts))
		for j, p := range parts {
			quoted[j] = regexp.QuoteMeta(p)
		}
		re, err := regexp.Compile(fmt.Sprintf("^%s$", strings.Join(quoted, `(.+)`)))
		if err != nil {
			return "", false
		}
		m := re.FindStringSubmatch(got[i])
		if len(m) < 2 || slices.ContainsFunc(m[1:], func(c string) bool { return c != cmp.Or(checkout, m[1]) }) {
			return "", false
		}
		checkout = m[1]
	}
	if checkout == "" {
		return filepath.Clean(cwd), cwd != ""
	}
	return resolvedDir(checkout, cwd), filepath.IsAbs(checkout) || cwd != ""
}

// ownSourceRoot reports whether dir is the root of a checkout of this guard's module.
func ownSourceRoot(dir string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	return err == nil && modfile.ModulePath(data) == ownModule
}

// hasMagusBinary reports whether root already holds a `magus`. Anything but a clean
// "does not exist" counts as present, so an unreadable root keeps the deny.
func hasMagusBinary(root string) bool {
	_, err := os.Lstat(filepath.Join(root, "magus"))
	return !errors.Is(err, fs.ErrNotExist)
}

// ownBuildOutcome is the correction rankOwnBuild applies to a raw-tool deny of a go
// command in a checkout of magus. It records whether the call is the bootstrap, whether
// its line carries exactly the bootstrap's prefix, whether root already has a binary and
// whether the call shared its line with something else. It also holds the verdict to use
// when the bootstrap stands alone in a root with none.
type ownBuildOutcome struct {
	root string
	// Remedies carry their root even when the call starts there: a host may report
	// its session directory instead of the native shell tool's workdir on a retry.
	bootstrapArgv []string
	bootstrap     bool
	prefixed      bool
	link          bool
	hasBinary     bool
	multipleCmds  bool
	// others is the rest of the call's line, as besideGoCall renders it.
	others   []string
	advisory ShellVerdict
	// lease is the lease the call acts under, "" for the orchestrator, a person or the
	// checkout's integrator. A worker never builds the binary: there is one per base, the
	// integrator builds it and the main session places it.
	lease string
	// checkoutBuild refuses job.CheckoutBootstrapScript to a lease that does not own the
	// checkout it names; it is the whole outcome for that line.
	checkoutBuild denial
}

// apply layers this outcome onto v, the raw-tool deny it refines.
func (o *ownBuildOutcome) apply(ctx context.Context, v ShellVerdict) ShellVerdict {
	switch {
	case o.lease != "" && (o.bootstrap || o.link || !o.hasBinary):
		// Replaces every pass-through and every "get one with" below: each names a build.
		v.Why = fmt.Sprintf(`%s
%s`, onePerBase, denial{Say: v.Deny, Why: v.Why}.full())
		v.Deny = workerBuildVerdict
		v.Next, v.Lead = nil, ""
		next, ok := placementNext(ctx, o.root, denyRuleRawTool, o.lease)
		if !ok {
			v.Deny = "a worker does not build magus, and no script serves " + placementSituation + " to place it"
			v.Why += "\n" + noPlacementScript
			return v
		}
		return v.withRemedy(v.Deny, next)
	case o.bootstrap && o.multipleCmds:
		v.Why = denial{Say: v.Deny, Why: v.Why}.full()
		v.Deny = fmt.Sprintf("magus workspace: the bootstrap runs only alone on its line; drop %s.", dropList(o.others))
		v.Next, v.Lead = nil, ""
		return v.withRemedy(v.Deny, hint.NextForDenyRemedy(string(denyRuleRawTool), o.bootstrapArgv, bootstrapWhy))
	case o.hasBinary && (o.bootstrap || o.link):
		v.Why = denial{Say: v.Deny, Why: v.Why}.full()
		v.Deny = fmt.Sprintf("magus workspace: not a bootstrap: %s already has a magus binary; %s.", o.root, binaryRemedy(ctx, true, o.root, "", true).say)
		v.Next, v.Lead = nil, ""
		return v
	case o.hasBinary:
		return v
	case o.bootstrap && o.prefixed:
		return o.advisory
	}
	v.Why = fmt.Sprintf(`%s
%s`, bootstrapWhy, denial{Say: v.Deny, Why: v.Why}.full())
	v.Deny = fmt.Sprintf("magus workspace: %s has no magus binary yet; one command builds it.", o.root)
	v.Next, v.Lead = nil, ""
	return v.withRemedy(v.Deny, hint.NextForDenyRemedy(string(denyRuleRawTool), o.bootstrapArgv, bootstrapWhy))
}

// dropList quotes each part of a line to drop, joined for a sentence.
func dropList(parts []string) string {
	quoted := make([]string, len(parts))
	for i, p := range parts {
		quoted[i] = fmt.Sprintf("`%s`", p)
	}
	switch len(quoted) {
	case 0:
		return "everything else on it"
	case 1:
		return quoted[0]
	}
	return fmt.Sprintf("%s and %s", strings.Join(quoted[:len(quoted)-1], ", "), quoted[len(quoted)-1])
}

// besideGoCall renders every command on a line but its first go call, each with the
// operator that joins it to the line, as the reader would delete it: `| tail -5`,
// `; ls -la magus`, or `cd x &&` for one ahead of the call.
func besideGoCall(command string, d Dialect) []string {
	f, err := parseFile(command, d)
	if err != nil {
		return nil
	}
	type part struct{ op, text string }
	var parts []part
	var walk func(st *syntax.Stmt, op string)
	walk = func(st *syntax.Stmt, op string) {
		if bin, ok := st.Cmd.(*syntax.BinaryCmd); ok && len(st.Redirs) == 0 && !st.Negated && !st.Background {
			walk(bin.X, op)
			walk(bin.Y, bin.Op.String())
			return
		}
		var b strings.Builder
		if syntax.NewPrinter(syntax.SingleLine(true)).Print(&b, st) != nil {
			return
		}
		parts = append(parts, part{op, strings.TrimSpace(b.String())})
	}
	for i, st := range f.Stmts {
		op := ""
		if i > 0 {
			op = ";"
		}
		walk(st, op)
	}
	goAt := slices.IndexFunc(parts, func(p part) bool {
		cmds, ok := ParseCommandsDialect(p.text, d)
		return ok && slices.ContainsFunc(cmds, func(c hint.Invocation) bool { return c.Name == "go" })
	})
	var out []string
	for i, p := range parts {
		switch {
		case i == goAt:
		case i < goAt:
			out = append(out, fmt.Sprintf("%s %s", p.text, parts[i+1].op))
		default:
			out = append(out, strings.TrimSpace(fmt.Sprintf("%s %s", p.op, p.text)))
		}
	}
	return out
}

// newOwnBuildOutcome builds the outcome rankOwnBuild layers onto the deny for denied.
func newOwnBuildOutcome(ctx context.Context, deps Dependencies, command string, d Dialect, denied hint.Invocation, call goCall, root string, multipleCmds bool, cwd string) *ownBuildOutcome {
	where := "this checkout"
	argv := strings.Fields(ward.BootstrapCommand)
	if env, goArgv, ok := bootstrapParts(); ok {
		argv = slices.Concat([]string{env, "go", "-C", root}, goArgv[1:])
	}
	if root != filepath.Clean(cwd) {
		where = root
	}
	rule := denyRule{Name: denyRuleRawTool, Arg: resolvedCommand(denied)}
	workspaceShell := matchWorkspaceShell(deps.ShellRules, command, d)
	lease := deps.lease
	if me, ok := actingLiveLease(ctx, deps, lease); ok && integrates(me, spawnedAs(deps.facts, deps.caller.Agent), root) {
		lease = ""
	}
	return &ownBuildOutcome{
		lease:         lease,
		root:          root,
		bootstrapArgv: argv,
		bootstrap:     call.bootstrapsMagus(),
		prefixed:      freshBootstrap(command, d),
		link:          call.linksMagus(),
		hasBinary:     hasMagusBinary(root),
		multipleCmds:  multipleCmds,
		others:        besideGoCall(command, d),
		advisory: strengthenWithWorkspace(ShellVerdict{
			Context: fmt.Sprintf("magus workspace: bootstrap allowed because %s has no magus binary yet: use ./magus from then on.", where),
			Why:     "A bootstrap is the one go command allowed here: " + bootstrapWhy,
			Rule:    rule,
		}, workspaceShell),
	}
}

// ownBuildVerdict is the BOOTSTRAP correction for a go command aimed at magus's own
// module: a fresh checkout has no ./magus, and every route to one runs through magus or
// a raw toolchain command. ward.BootstrapCommand, alone on its line, in a root with no binary
// yet, is advised through instead of denied, and every other raw go command there is
// served it. Nil when the line holds no go command denied in a checkout of magus.
//
// A -C outside the workspace passes the pure rule, since a foreign tree is not its to
// funnel; a -C into another checkout of magus is this repository's policy to judge
// (hack/policy/guard.buzz), bootstrap included.
//
// It reads the filesystem, so it lives beside Judge rather than inside Evaluate.
func ownBuildVerdict(ctx context.Context, deps Dependencies, cwd, command string, d Dialect) *ownBuildOutcome {
	if cwd == "" {
		return nil
	}
	cmds, parsed := ParseCommandsDialect(command, d)
	if !parsed {
		return nil
	}
	hook := checkoutHook(hookLocation(ctx, deps).workspace)
	if dir, ok := checkoutBootstrapDir(cmds, cwd, hook); ok {
		if refused := denyCheckoutBootstrap(ctx, deps, command, hook, dir); refused.refused() {
			return &ownBuildOutcome{checkoutBuild: refused}
		}
		return nil
	}
	i := slices.IndexFunc(cmds, func(c hint.Invocation) bool { return rawToolDenied(deps, c) })
	if i < 0 {
		return nil
	}
	call, ok := readGoCall(cmds[i])
	if !ok {
		return nil
	}
	if checkout, declared := declaredFallback(hookLocation(ctx, deps).workspace, command, cwd); declared {
		// The match leaves room beside the call only for a cd into checkout.
		oc := newOwnBuildOutcome(ctx, deps, command, d, cmds[i], call, checkout, false, cwd)
		oc.bootstrap, oc.prefixed = true, true
		return oc
	}
	if root := call.buildRoot(cwd); ownSourceRoot(root) {
		return newOwnBuildOutcome(ctx, deps, command, d, cmds[i], call, root, len(cmds) > 1, cwd)
	}
	return nil
}

// rankOwnBuild refines a raw-tool deny with the bootstrap correction; every other verdict
// passes through untouched.
func rankOwnBuild(ctx context.Context, v ShellVerdict, oc *ownBuildOutcome) ShellVerdict {
	switch {
	case oc == nil:
		return v
	case oc.checkoutBuild.refused():
		return stronger(v, ShellVerdict{Deny: oc.checkoutBuild.Say, Why: oc.checkoutBuild.Why, Rule: denyRule{Name: denyRuleRawTool}})
	case v.Rule.Name != denyRuleRawTool || v.Deny == "":
		return v
	}
	return oc.apply(ctx, v)
}

// checkoutBootstrapDir is the checkout a line's magus call hands hook, the
// workspace's checkout.bootstrap: the -C operand after `--`, else cwd.
// ok is false for a line running no such call.
func checkoutBootstrapDir(cmds []hint.Invocation, cwd, hook string) (string, bool) {
	for _, c := range cmds {
		words := magusSubcommandWords(c.Args)
		if c.Name != "magus" || len(words) < 2 || words[0] != "buzz" || !jobs.RunsCheckoutHook(words[1], hook) || buzzRunsNoMain(c.Args) {
			continue
		}
		var rest []string
		if dash := slices.Index(c.Args, "--"); dash >= 0 {
			rest = c.Args[dash+1:]
		}
		for i, a := range rest {
			dir, joined := strings.CutPrefix(a, "-C=")
			if !joined {
				if a != "-C" || i+1 >= len(rest) {
					continue
				}
				dir = rest[i+1]
			}
			if !filepath.IsAbs(dir) {
				dir = filepath.Join(cwd, dir)
			}
			return filepath.Clean(dir), true
		}
		return filepath.Clean(cwd), true
	}
	return "", false
}

// buzzRunsNoMain reports whether a `magus buzz` argv sets -t or --check.
// A flag set that does not parse is no test run, so the guard fails closed.
func buzzRunsNoMain(args []string) bool {
	i := slices.Index(args, "buzz")
	if i < 0 {
		return false
	}
	rest := args[i+1:]
	if dash := slices.Index(rest, "--"); dash >= 0 {
		rest = rest[:dash]
	}
	fs := flag.NewFlagSet("buzz", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	buzz := flags.BindBuzz(fs)
	if fs.Parse(rest) != nil {
		return false
	}
	return buzz.Test || buzz.Check
}

// checkoutHook is the checkout.bootstrap the workspace at root declares. A
// magus.yaml that does not load declares none here: the load rules say why.
func checkoutHook(root string) string {
	hook, err := jobs.CheckoutHook(root)
	if err != nil {
		return ""
	}
	return hook
}

// unpinnedRebuild is why a worker whose checkout moved still builds nothing.
const unpinnedRebuild = "A row that moved the checkout it owns asks the root for a placement too: " +
	"a ./magus it built there is pinned by no row, so the root's hook would not run it."

// denyCheckoutBootstrap refuses a build of ./magus in dir under a
// worker's lease. The root and the integrator run it, then pin what it
// built. The job holding dir does not: its build would judge its calls.
func denyCheckoutBootstrap(ctx context.Context, deps Dependencies, command, hook, dir string) denial {
	if deps.lease == "" {
		return denial{}
	}
	if me, live := actingLiveLease(ctx, deps, deps.lease); live && actingIntegrator(ctx, deps, me, command) {
		return denial{}
	}
	return denial{
		Say: fmt.Sprintf("magus workspace: `magus buzz %s -- -C %s` builds ./magus under lease %s; the root places it.", hook, dir, deps.lease),
		Why: workerBuildVerdict + ". Only the root and the checkout's integrator run it.\n" + onePerBase + "\n" + unpinnedRebuild,
	}
}
