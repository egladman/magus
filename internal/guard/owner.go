package guard

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/contract"
	"github.com/egladman/magus/internal/guard/builtin"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/interp"
	"github.com/egladman/magus/internal/ward"
	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/libs/xdg"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

// The workspace a call changes owns it and sets its house style. The session's
// guard.session rule and its leases follow the call wherever it lands.

// advisorySessionRuleAbsent names the notice that a call left for another repository while
// this workspace's policy has no rule that follows it there.
const advisorySessionRuleAbsent hint.MarkerKind = "session-rule-absent"

// errNoPolicy is a workspace with no magusfile, so no house style to hold a call to.
var errNoPolicy = errors.New("the workspace has no magusfile")

// ownerRefusal is why another workspace's policy may not run, which refuses the call.
type ownerRefusal struct {
	rule denyRuleName
	denial
}

func (r *ownerRefusal) Error() string { return r.full() }

// callOwner is a workspace other than the session's, and the calls on a line it owns.
type callOwner struct {
	root string
	// dir is where its first call runs.
	dir   string
	calls []types.CommandInvocation
}

// callOwners says who judges one line.
type callOwners struct {
	// home is whether the session's workspace owns a call, and calls are those it owns.
	home   bool
	calls  []types.CommandInvocation
	others []callOwner
}

// homeRoot is the session's workspace, whose policy deps holds. It is "" when deps cannot
// load another's, so no call has another owner.
func homeRoot(deps Dependencies, at location) string {
	if deps.RulesOf == nil {
		return ""
	}
	return cmp.Or(deps.PolicyRoot, at.workspace)
}

// sessionLocation is at for a session whose directory moved into another repository. Its
// leases and once-markers stay in its own workspace's store; only dir is there.
func sessionLocation(deps Dependencies, at location) location {
	home := cmp.Or(deps.SessionRoot, homeRoot(deps, location{}))
	if ownerBeyond(at.workspace, home) == "" {
		return at
	}
	session := locateHook(deps, home)
	if session.cacheDir == "" {
		return at
	}
	session.dir = at.dir
	return session
}

// sessionWorkspace is the workspace guard.session is told of: at's, or the session's own
// when the host's directory has moved into another repository.
func sessionWorkspace(deps Dependencies, at location) string {
	if home := homeRoot(deps, at); ownerBeyond(at.workspace, home) != "" {
		return home
	}
	return at.workspace
}

// ownerBeyond is the root of the workspace holding dir when that is another repository
// than home's. It is "" otherwise, and when dir is in no workspace.
func ownerBeyond(dir, home string) string {
	if dir == "" || home == "" {
		return ""
	}
	dir = canonicalPath(dir)
	for {
		if info, err := os.Stat(dir); err == nil && info.IsDir() || dir == filepath.Dir(dir) {
			break
		}
		dir = filepath.Dir(dir)
	}
	root, err := workspace.FindRoot(dir)
	if err != nil || sameRepository(root, home) {
		return ""
	}
	return root
}

// sameRepository reports two roots in checkouts of one repository. Separate clones are
// two: each has its own committed policy.
func sameRepository(a, b string) bool {
	a, b = canonicalPath(a), canonicalPath(b)
	if a == b {
		return true
	}
	_, commonA, okA := gitCheckout(a)
	_, commonB, okB := gitCheckout(b)
	if okA && okB {
		return canonicalPath(commonA) == canonicalPath(commonB)
	}
	root, others, err := vcs.Checkouts(a)
	return err == nil && (canonicalPath(root) == b || slices.ContainsFunc(others, func(o string) bool { return canonicalPath(o) == b }))
}

// namesCheckout reports a call about the checkout it runs in, or a pull request of it: the
// calls another workspace can own.
func namesCheckout(c hint.Invocation) bool {
	switch path.Base(c.Name) {
	case "git", "hg", "sl", "jj":
		return true
	}
	return ghPullRequestVerb(c) != ""
}

// changesCheckout reports a namesCheckout call that does more than read or fetch.
func changesCheckout(c hint.Invocation) bool {
	switch c.Name = path.Base(c.Name); c.Name {
	case "git", "hg", "sl", "jj":
		return !readOnlyInvocation(c, false, nil) && !onlyFetches(c)
	}
	return changesPullRequest(c)
}

// onlyFetches reports a call that brings in another repository's commits and writes no
// working tree, index or local branch. `jj git fetch` is never one: it moves tracked
// bookmarks and abandons commits.
func onlyFetches(c hint.Invocation) bool {
	sub, rest := vcsSubcommand(c)
	switch {
	case c.Name == "git" && parseGit(c.Args).configured:
		return false
	case c.Name == "git" && sub == "fetch":
		return takesOnly(rest, fetchFlags) && !slices.ContainsFunc(operands(rest, "jo"), writesLocalRef)
	case c.Name == "git" && sub == "remote":
		return len(rest) > 0 && rest[0] == "update" && takesOnly(rest[1:], []string{"-p", "--prune"})
	case c.Name == "hg" || c.Name == "sl":
		return sub == "pull" && takesOnly(c.Args, pullFlags)
	}
	return false
}

// takesOnly reports args whose every flag is one of flags. An abbreviated or bundled flag is not.
func takesOnly(args, flags []string) bool {
	return !slices.ContainsFunc(args, func(a string) bool {
		name, _, _ := strings.Cut(a, "=")
		return strings.HasPrefix(a, "-") && !slices.Contains(flags, name)
	})
}

// fetchFlags are git fetch's flags that leave every local branch and setting alone. --refmap,
// --stdin, --prune-tags and --set-upstream do not, and --upload-pack names a program.
var fetchFlags = []string{
	"--all", "-a", "--append", "--atomic", "--auto-gc", "--deepen", "--depth", "--dry-run", "-f", "--force",
	"-j", "--jobs", "-k", "--keep", "--multiple", "-n", "--no-auto-gc", "--no-recurse-submodules", "--no-tags",
	"-p", "--porcelain", "--progress", "--prune", "-q", "--quiet", "--shallow-exclude", "--shallow-since",
	"-t", "--tags", "--unshallow", "-v", "--verbose", "-4", "--ipv4", "-6", "--ipv6",
}

// pullFlags are hg and sl pull's flags that update no working copy and no bookmark.
var pullFlags = []string{
	"-R", "--repository", "--cwd", "-r", "--rev", "-b", "--branch", "-f", "--force", "-q", "--quiet", "-v", "--verbose",
	"-y", "--noninteractive", "--insecure",
}

// writesLocalRef reports a fetch operand that may store what it fetches outside the remotes'
// own refs. A word only running the line reveals may.
func writesLocalRef(operand string) bool {
	_, dst, stored := strings.Cut(operand, ":")
	return operand == "" || strings.ContainsAny(operand, "$`") || stored && dst != "" && !strings.HasPrefix(dst, "refs/remotes/")
}

func changesPullRequest(c hint.Invocation) bool {
	return ghPullRequestVerb(c) != "" && !ghReadOnly(c.Args)
}

// placeOwners places each call on the line with the workspace it changes. A call magus
// cannot place is the session's. A read of another repository has no owner, and on its own
// leaves the line the session's.
func placeOwners(deps Dependencies, in commandRuleInput, at location) callOwners {
	home := homeRoot(deps, at)
	if home == "" {
		return callOwners{home: true}
	}
	start := cmp.Or(at.dir, at.workspace)
	located, ok := locateCalls(in.command, in.dialect, start, namesCheckout, false)
	if !ok || len(located) == 0 {
		return callOwners{home: true}
	}
	key := func(program string, args []string) string {
		return strings.Join(append([]string{path.Base(program)}, args...), "\x00")
	}
	out := callOwners{}
	// The calls on the line by spelling: who owns each, and which are home's or only read.
	owners, homes, reads := map[string][]int{}, map[string]bool{}, map[string]bool{}
	for _, c := range located {
		root, dir := "", start
		if at, placed := callDirectory(c, start); placed {
			dir, root = at, ownerBeyond(at, home)
		}
		k := key(c.inv.Name, c.inv.Args)
		switch {
		case root == "":
			homes[k] = true
			continue
		case !changesCheckout(c.inv):
			reads[k] = true
			continue
		}
		i := slices.IndexFunc(out.others, func(o callOwner) bool { return o.root == root })
		if i < 0 {
			i = len(out.others)
			out.others = append(out.others, callOwner{root: root, dir: dir})
		}
		if !slices.Contains(owners[k], i) {
			owners[k] = append(owners[k], i)
		}
	}
	if len(out.others) == 0 {
		return callOwners{home: true}
	}
	for _, c := range commandInvocations(in.command, in.dialect, at.dir) {
		k := key(c.Program, c.Args)
		for _, i := range owners[k] {
			out.others[i].calls = append(out.others[i].calls, c)
		}
		if (owners[k] != nil || reads[k]) && !homes[k] || c.Program == "cd" || c.Program == "pushd" || c.Program == "popd" {
			continue
		}
		out.home, out.calls = true, append(out.calls, c)
	}
	return out
}

// callDirectory is the directory a call runs in, on a line starting in start. False when
// only running the line reveals it.
func callDirectory(c locatedCall, start string) (string, bool) {
	if c.unfollowed && c.stays && !vcsRelocates(c.inv.Name, c.inv.Args) {
		return cmp.Or(c.at.dir, start), true
	}
	site, placed := placedPush(c)
	return cmp.Or(site.dir, start), placed
}

// denyPlacement refuses a line for where a change on it lands. That is a pull request in
// another repository's checkout, a place only running the line reveals, or a workspace
// whose policy may not run.
func denyPlacement(ctx context.Context, deps Dependencies, in commandRuleInput, at location) (denyRuleName, denial) {
	if deps.RulesOf == nil {
		return "", denial{}
	}
	if d := pullRequestElsewhere(in, at); d.refused() {
		return denyRulePullRequestCheckout, d
	}
	if d := changeUnplaced(in, at); d.refused() {
		return denyRuleChangeUnplaced, d
	}
	for _, o := range placeOwners(deps, in, at).others {
		refusal := &ownerRefusal{}
		if _, err := deps.RulesOf(ctx, o.root); errors.As(err, &refusal) {
			return refusal.rule, refusal.denial
		}
	}
	return "", denial{}
}

// changeUnplaced refuses a call an owner would decide when only running the line reveals
// its directory: no repository's rules could be asked about it.
func changeUnplaced(in commandRuleInput, at location) denial {
	calls, _ := locateCalls(in.command, in.dialect, cmp.Or(at.dir, at.workspace), changesCheckout, false)
	moved := assignsVariable(in.command, in.dialect, "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR")
	for _, c := range calls {
		_, placed := callDirectory(c, at.dir)
		if placed && (!moved || path.Base(c.inv.Name) != "git") {
			continue
		}
		return denial{
			Say: fmt.Sprintf("only running the line shows where %#q runs; spell its directory as a literal path, with `cd` or `-C`.", changeSpelling(c.inv)),
			Why: "The repository a change lands in judges it. Read as this workspace's own, the change would skip that repository's rules and the person's consent for them.",
		}
	}
	return denial{}
}

// changeSpelling is how a line spells a changesCheckout call.
func changeSpelling(c hint.Invocation) string {
	if verb := ghPullRequestVerb(c); verb != "" {
		return fmt.Sprintf("gh pr %s", verb)
	}
	return moverSpelling(c)
}

// placeInputOwners is placeOwners for what the host sent: a file write's path, or a line.
func placeInputOwners(deps Dependencies, input string, isPath bool, at location) callOwners {
	if !isPath {
		return placeOwners(deps, commandRuleInput{command: input, dialect: effectiveDialect(deps.ShellDialect)}, at)
	}
	if root := ownerBeyond(resolvePath(cmp.Or(at.dir, at.workspace), input), homeRoot(deps, at)); root != "" {
		return callOwners{others: []callOwner{{root: root}}}
	}
	return callOwners{home: true}
}

// houseRequest is req as the session's own guard.command sees it: its own calls, and what
// they publish.
func (o callOwners) houseRequest(ctx context.Context, deps Dependencies, in commandRuleInput, req types.CommandRequest, at location) types.CommandRequest {
	if len(o.others) == 0 {
		return req
	}
	home := homeRoot(deps, at)
	req.Commands = o.calls
	req.Push = commandPush(ctx, deps, in, at, func(dir string) bool { return ownerBeyond(dir, home) == "" })
	if site, ok := locateCheckout(in.command, in.dialect, cmp.Or(at.dir, at.workspace)); ok && ownerBeyond(site.dir, home) != "" {
		req.Checkout = nil
	}
	return req
}

// request is req as the owner's guard.command sees it. The caller's job row and checkouts
// are the session's store's, and name nothing in another repository.
func (o callOwner) request(ctx context.Context, theirs Dependencies, in commandRuleInput, req types.CommandRequest, at location) types.CommandRequest {
	req.Lease, req.OwnedCheckouts, req.Spawns, req.Writes, req.Unplaced = nil, nil, nil, nil, false
	req.Dir, req.Workspace, req.Commands = o.dir, o.root, o.calls
	req.Push = commandPush(ctx, theirs, in, at, func(dir string) bool { return dir != "" && ownerBeyond(dir, o.root) == "" })
	req.Checkout = nil
	records := slices.ContainsFunc(o.calls, func(c types.CommandInvocation) bool {
		inv := hint.Invocation{Name: c.Program, Args: c.Args}
		return isPush(inv) || recordsCommit(inv)
	})
	if records && theirs.CheckoutState != nil {
		req.Checkout = theirs.CheckoutState(ctx, o.dir)
	}
	return req
}

// ownerSite is where the policy of the workspace at root judges a call running in dir.
func ownerSite(theirs Dependencies, root, dir string) location {
	site := locateHook(theirs, root)
	site.workspace, site.dir = root, dir
	return site
}

// policySide is one workspace's policy about to be asked, and where it keeps what it says.
type policySide struct {
	deps Dependencies
	at   location
	// facts are the once-markers its rules read, and notes those of a notice about them.
	facts, notes hint.Gate
}

// ownerSide loads the policy of the workspace at root to judge a call running in dir, with
// the context to ask it under. The error is refuseForOwner's.
func ownerSide(ctx context.Context, deps Dependencies, who hookAttribution, at location, root, dir string) (policySide, context.Context, error) {
	theirs, err := deps.RulesOf(ctx, root)
	if err != nil {
		return policySide{}, ctx, err
	}
	site := ownerSite(theirs, root, dir)
	if site.cacheDir == "" {
		return policySide{}, ctx, fmt.Errorf("it has no cache directory magus can find, and `%s -C %s %s` names what is wrong", hint.BinaryName(), shellQuoted(root), hint.Ls.Leaf())
	}
	// Its once-markers stay with the session, apart from every other owner's.
	gate := hint.NewGate(at.cacheDir, fmt.Sprintf("%s/owner-%s", who.factsKey(), shortHash(canonicalPath(root))))
	return policySide{deps: theirs, at: site, facts: gate, notes: gate}, context.WithValue(ctx, locationKey{}, site), nil
}

// sessionCall binds rule to the call the session makes, nil when it has no say. A failure
// names the seam, since the seam asking is guard.command's or guard.write's.
func (s policySide) sessionCall(rule workspace.SessionRule, req *types.SessionRequest) ruleCall {
	if rule == nil || req == nil {
		return nil
	}
	return func(ctx context.Context) (verdict.Verdict, error) {
		got, err := rule(ctx, *req, s.facts)
		if err != nil {
			return got, fmt.Errorf("%s: %w", seamSession.member(), err)
		}
		if got.Decision != verdict.Defer && got.Decision != "" {
			got.Rule = cmp.Or(got.Rule, string(seamSession))
		}
		return got, nil
	}
}

// sessionThen asks session, then house unless session denied, and keeps the stricter
// answer. Nil when both are.
func sessionThen(session, house ruleCall) ruleCall {
	if session == nil {
		return house
	}
	if house == nil {
		return session
	}
	return func(ctx context.Context) (verdict.Verdict, error) {
		got, err := session(ctx)
		if user, ok := ctx.Value(userAnswerKey{}).(*userAnswer); ok && user.wrapped {
			user.workspace = true
		}
		if err != nil || got.Decision == verdict.Deny {
			return got, err
		}
		then, err := house(ctx)
		return verdict.Stricter(got, then), err
	}
}

// approvedRules resolves the approved side of sessionThen, nil when no approval authority
// is wired.
func approvedRules[Rule any](side policySide, session *types.SessionRequest, approved func(context.Context) (Rule, error), bind func(Rule) ruleCall) func(context.Context) (ruleCall, error) {
	if approved == nil && side.deps.ApprovedSessionRule == nil {
		return nil
	}
	return func(ctx context.Context) (ruleCall, error) {
		var first, then ruleCall
		if side.deps.ApprovedSessionRule != nil {
			rule, err := side.deps.ApprovedSessionRule(ctx)
			if err != nil {
				return nil, err
			}
			first = side.sessionCall(rule, session)
		}
		if approved != nil {
			rule, err := approved(ctx)
			if err != nil {
				return nil, err
			}
			then = bind(rule)
		}
		return sessionThen(first, then), nil
	}
}

func sessionWrite(session *types.SessionRequest) *types.WriteRequest {
	if session == nil {
		return nil
	}
	return session.Write
}

// refuseForOwner is judged once err kept the owner's policy from running, and false when
// the owner has no policy and nothing is refused.
func refuseForOwner(judged verdict.Judgment, root string, err error) (verdict.Judgment, bool) {
	if errors.Is(err, errNoPolicy) {
		return judged, false
	}
	refusal := &ownerRefusal{}
	if !errors.As(err, &refusal) {
		refusal = &ownerRefusal{rule: denyRulePolicyUnloaded, denial: denial{Say: fmt.Sprintf("the policy of %s, which judges this call, did not load: %v", root, err)}}
	}
	judged.Decision, judged.Context = verdict.Deny, ""
	judged.Reason, judged.Rule = refusal.full(), string(refusal.rule)
	return judged, true
}

// namingOwner says which workspace's policy refused, and why when it did not load.
func namingOwner(judged verdict.Judgment, root string, theirs Dependencies) verdict.Judgment {
	switch {
	case judged.Decision != verdict.Deny:
	case theirs.LoadFailure != nil && (judged.Rule == string(denyRulePolicyUnloaded) || judged.Rule == string(denyRuleStaleBinary)):
		judged.Rule, judged.NextSteps = string(denyRulePolicyUnloaded), nil
		judged.Reason = denial{
			Say: fmt.Sprintf("the policy of %s, which judges this call, did not load: %s", root, strings.Join(strings.Fields(theirs.LoadFailure.Error()), " ")),
			Why: judged.Reason,
		}.full()
	default:
		judged.Reason = fmt.Sprintf("the policy of %s refuses this call: %s", root, judged.Reason)
	}
	return judged
}

// ownerRules is Dependencies.RulesOf: root's rules, once the person listed root and this
// magus is one it may be judged by. No Buzz of root's runs before both hold.
func (w Wiring) ownerRules(ctx context.Context, root string) (Dependencies, error) {
	if _, err := interp.Find(root); errors.Is(err, interp.ErrNoMagusfile) {
		return Dependencies{}, errNoPolicy
	}
	if err := w.mayRun(root); err != nil {
		return Dependencies{}, err
	}
	cfg, err := config.LoadWithRoot("", root)
	if unknown := (*config.UnknownKeysError)(nil); err != nil && !errors.As(err, &unknown) {
		return Dependencies{}, err
	}
	// The authority is a revision of w.Root's repository, which root's does not hold.
	other := w
	other.Root, other.Authority, other.Config = root, "", cfg
	// The one pending snapshot write and its cache directory are the session's.
	ctx = context.WithValue(ctx, snapshotWriteKey{}, (*snapshotWrite)(nil))
	deps, _ := workspaceDependencies(ctx, other)
	return deps, nil
}

// mayRun is nil once the person listed the workspace at root and this magus is one its Buzz
// may run under. It runs none of that Buzz.
func (w Wiring) mayRun(root string) error {
	listed := w.Config.User.KnowledgeWorkspaces
	if !listsWorkspace(listed, root) {
		return unlistedRefusal(listed, root)
	}
	if d := ward.CheckRequiredVersion(config.RequiredVersionAt(root), w.BinaryVersion); d != nil {
		return mismatchRefusal(root, d)
	}
	skew, err := contract.Check(root)
	if err != nil {
		return mismatchRefusal(root, fmt.Errorf("its contract could not be read: %w", err))
	}
	if skew.Differs() {
		return mismatchRefusal(root, skew.Diagnostic())
	}
	return nil
}

// mayOpen is mayRun for a root a judgment is about to open, which runs its Buzz. The
// session's own repository needs no listing.
func (d Dependencies) mayOpen(root string) error {
	if d.MayRun == nil || root == "" || d.PolicyRoot != "" && sameRepository(root, d.PolicyRoot) {
		return nil
	}
	return d.MayRun(root)
}

// listsWorkspace reports whether the person listed root, or another checkout of its
// repository.
func listsWorkspace(listed []config.KnowledgeWorkspace, root string) bool {
	return slices.ContainsFunc(listed, func(e config.KnowledgeWorkspace) bool {
		at, err := e.Root()
		return err == nil && sameRepository(at, root)
	})
}

var notWorkspaceName = regexp.MustCompile(`[^a-z0-9]+`)

func unlistedRefusal(listed []config.KnowledgeWorkspace, root string) *ownerRefusal {
	name := cmp.Or(strings.Trim(notWorkspaceName.ReplaceAllString(strings.ToLower(filepath.Base(root)), "-"), "-"), "other")
	base := name
	for n := 2; slices.ContainsFunc(listed, func(e config.KnowledgeWorkspace) bool { return e.Name == name }); n++ {
		name = fmt.Sprintf("%s-%d", base, n)
	}
	file := filepath.Join("$XDG_CONFIG_HOME", "magus", config.Filename)
	if dir, err := xdg.ConfigDir(); err == nil {
		file = filepath.Join(dir, "magus", config.Filename)
	}
	return &ownerRefusal{rule: denyRuleWorkspaceUnlisted, denial: denial{
		Say: fmt.Sprintf("the person has not listed %s: ask them to add `{name: %s, path: %s}` under user.knowledge_workspaces in %s, or use a session started in %s",
			root, name, root, file, root),
		Why: "The owner of a change judges it, and judging runs that repository's Buzz. Listing it is the person's consent, so an agent cannot add the entry.",
	}}
}

func mismatchRefusal(root string, why error) *ownerRefusal {
	return &ownerRefusal{rule: denyRuleWorkspaceVersionMismatch, denial: denial{
		Say: fmt.Sprintf("this magus may not run the policy of %s; make the change from a session started in %s: %s", root, root, firstLine(why.Error())),
		Why: "A policy judged by a magus it was not written for can pass what it refuses, so the versions must match.",
	}}
}

// pullRequestElsewhere refuses a pull request call that names a repository its checkout is
// not a clone of: the checkout decides whose rules judge the call.
func pullRequestElsewhere(in commandRuleInput, at location) denial {
	start := cmp.Or(at.dir, at.workspace)
	calls, _ := locateCalls(in.command, in.dialect, start, changesPullRequest, false)
	assigned := assignsVariable(in.command, in.dialect, "GH_REPO")
	for _, c := range calls {
		site, placed := placedPush(c)
		if !placed {
			continue
		}
		name, named := namedRepository(c)
		if assigned {
			name, named = "", true
		} else if env := os.Getenv("GH_REPO"); !named && env != "" {
			name, named = env, true
		}
		if !named {
			continue
		}
		checkout, _ := claimedCheckout(cmp.Or(site.dir, start))
		if checkout != "" && vcs.HasRemote(checkout, name) {
			continue
		}
		return denial{
			Say: fmt.Sprintf("this pull request call names the repository %q, and %s is not a clone of it; run it from a checkout of that repository.",
				cmp.Or(name, "(known only once the line runs)"), cmp.Or(checkout, site.dir, start)),
			Why: "The checkout a call runs in says whose rules judge it, so a pull request cannot name another repository's.",
		}
	}
	return denial{}
}

// namedRepository is the repository a pull request call names with --repo or a URL, as
// owner/name. Named is true with "" when only running the line reveals it.
func namedRepository(c locatedCall) (name string, named bool) {
	_, repos, text := ghOptions(c.inv.Args)
	for i, a := range c.inv.Args {
		if text[i] {
			continue
		}
		if _, rest, ok := strings.Cut(a, "://"); ok && !slices.Contains(repos, a) {
			rest, _, _ = strings.Cut(rest, "/pull/")
			return ownerAndName(rest), true
		}
	}
	if len(repos) > 0 {
		return ownerAndName(repos[len(repos)-1]), true
	}
	for _, w := range c.pushArgs() {
		if _, ok := literalArg(w.Parts); ok || len(w.Parts) == 0 {
			continue
		}
		if lit, ok := w.Parts[0].(*syntax.Lit); ok && (strings.HasPrefix(lit.Value, "--repo=") || strings.HasPrefix(lit.Value, "-R")) {
			return "", true
		}
	}
	return "", false
}

// ownerAndName drops the host gh allows before owner/name.
func ownerAndName(repo string) string {
	parts := strings.Split(strings.TrimSuffix(strings.Trim(repo, "/"), ".git"), "/")
	if len(parts) < 2 {
		return ""
	}
	return strings.Join(parts[len(parts)-2:], "/")
}

// ownerSettled are the compiled rules of house style, which the owner's settings decide.
// One that protects the person, uncommitted work or what agents are told keeps the
// session's setting.
var ownerSettled = []denyRuleName{
	"compat-marker", "conflict-commit", "generated-write", "new-file", "new-source-dir",
	"push-gate", "push-unverified", "regen-source", "stage-all", "stage-classify",
}

// withSessionSettings is deps before withOwnerSettings, for a judgment nested in another.
func withSessionSettings(deps Dependencies) Dependencies {
	if deps.sessionBuiltins != nil {
		deps.Builtins, deps.sessionBuiltins = deps.sessionBuiltins, nil
	}
	return deps
}

// withOwnerSettings is deps with the strictest of the owners' settings for the
// ownerSettled rules, and each owner's magus\guard.shell rules. The session's settings
// stand for home, and for an owner that sets none or may not run.
func withOwnerSettings(ctx context.Context, deps Dependencies, owners callOwners) Dependencies {
	if len(owners.others) == 0 {
		return deps
	}
	home := owners.home
	session := deps
	var judges []Dependencies
	for _, o := range owners.others {
		theirs, err := deps.RulesOf(ctx, o.root)
		if err != nil {
			home = true
			continue
		}
		deps.ShellRules = slices.Concat(deps.ShellRules, theirs.ShellRules)
		if theirs.Builtins == nil {
			home = true
			continue
		}
		judges = append(judges, theirs)
	}
	if home {
		judges = append(judges, session)
	}
	settings := maps.Clone(session.Builtins)
	if settings == nil {
		settings = map[string]builtin.Setting{}
	}
	for _, rule := range ownerSettled {
		strictest, ok := judges[0].setting(string(rule))
		for _, j := range judges[1:] {
			s, _ := j.setting(string(rule))
			strictest = builtin.Stricter(strictest, s)
		}
		if ok {
			settings[string(rule)] = strictest
		}
	}
	deps.sessionBuiltins = session.Builtins
	if deps.sessionBuiltins == nil {
		deps.sessionBuiltins = map[string]builtin.Setting{}
	}
	deps.Builtins = settings
	return deps
}

// rememberOwners is rulesOf answering once per root, for the several steps of a judgment
// that ask.
func rememberOwners(rulesOf func(context.Context, string) (Dependencies, error)) func(context.Context, string) (Dependencies, error) {
	if rulesOf == nil {
		return nil
	}
	type answer struct {
		deps Dependencies
		err  error
	}
	seen := map[string]answer{}
	return func(ctx context.Context, root string) (Dependencies, error) {
		if a, ok := seen[root]; ok {
			return a.deps, a.err
		}
		deps, err := rulesOf(ctx, root)
		if ctx.Err() == nil {
			seen[root] = answer{deps, err}
		}
		return deps, err
	}
}

// adviseSessionRuleAbsent is the once-per-session notice that this workspace's rules did
// not follow a call into another repository, "" when one does or there are none.
func adviseSessionRuleAbsent(deps Dependencies, at location, who hookAttribution, root string) string {
	if deps.Policy == nil {
		return ""
	}
	policy := deps.Policy()
	if s, _ := deps.setting(string(advisorySessionRuleAbsent)); policy.SessionRule || !policy.CommandRule && !policy.WriteRule || s.Decision == builtin.Off {
		return ""
	}
	return hint.NewGate(at.cacheDir, who.callerKey()).Once(advisorySessionRuleAbsent, fmt.Sprintf(
		"magus workspace: only the rules of %s judged this call; a rule of yours that follows the session there is registered with magus\\guard.session", root))
}
