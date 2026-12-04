package guard

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"mvdan.cc/sh/v3/syntax"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/contract"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/job"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/libs/clikit/command"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

// unloadKind is why the binary judging a call cannot read the tree's guard policy.
type unloadKind int

const (
	// unloadNone is a tree that loaded, or a failure only its author fixes (a typo).
	unloadNone unloadKind = iota
	// unloadStale is a failed load of a checkout of magus
	// whose contract differs from the judging binary's.
	unloadStale
	// unloadNoBinary is a load failure in a checkout that holds no ./magus, so whatever
	// judges the call is a magus installed somewhere else.
	unloadNoBinary
)

// The rules denyUnloaded refuses under, while no side of the workspace's guard policy loads.
const (
	// denyRuleStaleBinary refuses every call that changes state while the binary judging
	// it cannot load the tree.
	denyRuleStaleBinary denyRuleName = "stale-binary"
	// denyRulePolicyUnloaded refuses a gated verb while the policy that registered its
	// seam's rule does not load.
	denyRulePolicyUnloaded denyRuleName = "policy-unloaded"
)

// unloadCause says why the working tree of at's workspace did not load
// its policy for a call under lease. The contracts say it, never the
// failure's wording. With no ./magus the judge is a PATH binary nobody
// pinned to this tree.
func unloadCause(ctx context.Context, loadFailure error, at location, lease string) unloadKind {
	root := at.workspace
	switch {
	case loadFailure == nil || root == "":
		return unloadNone
	case errors.Is(loadFailure, errNotCheckoutBinary), !hasMagusBinary(root):
		return unloadNoBinary
	case differs(judgedContract(ctx, at, lease, root)):
		return unloadStale
	}
	return unloadNone
}

func differs(skew contract.Skew, err error) bool {
	return err != nil || skew.Differs()
}

// judgedContract is the binary's contract against the tree a call under
// lease is judged by. A leased call reads its row's Authority (ADR 0045),
// or the checkout the row pins this binary in. Any other reads the
// working tree.
func judgedContract(ctx context.Context, at location, lease, root string) (contract.Skew, error) {
	if !ownSourceRoot(root) {
		return contract.Check(root)
	}
	// lease-authority refuses a row with no authority.
	row, ok := leaseRow(ctx, at, lease)
	if !ok || pinnedAuthority(row) == "" {
		return contract.Check(root)
	}
	skew, err := authorityContract(ctx, root, row.Authority)
	if err != nil || !skew.Differs() {
		return skew, err
	}
	if own, ok := checkoutContract(at, row); ok && !own.Differs() {
		return own, nil
	}
	return skew, nil
}

// pinnedAuthority is the authority row pins its calls to, "" for none. Only a
// declared or running row pins, so an ended id can be forked at a newer commit.
func pinnedAuthority(row jobtypes.Job) string {
	if row.State != jobtypes.StateDeclared && row.State != jobtypes.StateRunning {
		return ""
	}
	return row.Authority
}

// authorityRevision is the part of an authority version control resolves.
func authorityRevision(pinned string) string {
	revision, _ := types.ParseCheckpointToken(pinned)
	return revision
}

// currentTreeAtOtherAuthority requires both digests. An unreadable working
// tree or revision cannot establish which side needs repair.
func currentTreeAtOtherAuthority(root string, skew contract.Skew) bool {
	if skew.Revision == "" || !skew.Differs() {
		return false
	}
	tree, err := contract.Check(root)
	return err == nil && tree.Tree == skew.Binary
}

// authorityRecovery refuses a call under lease whose row recorded another
// contract; endsRow's lines pass before it. It names the exit line first,
// since that line always runs.
func authorityRecovery(ctx context.Context, at location, lease, revision string) denial {
	exit := "./" + hint.JobExit.With(shellWord(lease))
	row, ok := leaseRow(ctx, at, lease)
	if !ok || row.CheckoutRoot == "" {
		return denial{Say: fmt.Sprintf("Job %s uses another contract at %.12s; end it with `%s`, or have an unleased orchestrator locate its checkout before changing it.", lease, revision, exit)}
	}
	return denial{
		Say: fmt.Sprintf("magus matches the working tree, but job %s uses another contract at %.12s; end it with `%s` or have an unleased orchestrator reconcile it in %s.",
			lease, revision, exit, shellWord(row.CheckoutRoot)),
		Why: fmt.Sprintf("Its holder or an unleased orchestrator ends the job with `%s` and waits on it with `./%s`; neither reads the tree at the job's authority. "+
			"In the registered checkout, inspect `git status --short` and confirm that the intended branch preserves the work. "+
			"If work continues, review the staged and working changes and verify the intended contract is committed on the intended branch. "+
			"Only then run `./magus job advance %s` in the registered checkout and verify its authority against HEAD. See docs/conventions.md#recovering-a-checkout-binary.",
			exit, hint.JobWait.With(shellWord(lease)), shellWord(lease)),
	}
}

// authorityTrees holds each revision's contract digest, a string, by
// authorityKey. A revision's files never change, so a later or concurrent
// judgment reuses it. A failed read is never kept.
var authorityTrees sync.Map

type authorityKey struct{ root, pinned string }

// authorityContract is the binary's contract against root at an authority,
// kept by the whole value so a dirty patch is its own entry.
func authorityContract(ctx context.Context, root, pinned string) (contract.Skew, error) {
	rev := authorityRevision(pinned)
	key := authorityKey{root: root, pinned: pinned}
	if kept, ok := authorityTrees.Load(key); ok {
		if tree, ok := kept.(string); ok {
			bin, err := contract.Binary()
			if err != nil {
				return contract.Skew{}, err
			}
			return contract.Skew{Binary: bin, Tree: tree, Root: root, Revision: rev}, nil
		}
	}
	vc, err := openRevision(ctx, root, rev)
	if err != nil {
		return contract.Skew{}, err
	}
	skew, err := contract.CheckAt(ctx, vc, root, rev)
	if err = errors.Join(err, vc.close()); err != nil {
		return contract.Skew{}, fmt.Errorf("the authority %.12s is unreadable: %w", rev, err)
	}
	authorityTrees.Store(key, skew.Tree)
	return skew, nil
}

// revisionTree reads one revision of a checkout. Where the driver offers
// an object batch, every read at that revision shares one process.
type revisionTree struct {
	types.RevisionFileReader
	types.RevisionLister
	rev   string
	batch vcs.ObjectBatch
}

func (r revisionTree) ReadFileAt(ctx context.Context, root, rev, path string) (string, error) {
	if r.batch != nil && rev == r.rev {
		return r.batch.Read(path)
	}
	return r.RevisionFileReader.ReadFileAt(ctx, root, rev, path)
}

func (r revisionTree) close() error {
	if r.batch == nil {
		return nil
	}
	return r.batch.Close()
}

// openRevision is root's version control read at rev. A driver that
// cannot list a revision's files leaves the authority unreadable.
func openRevision(ctx context.Context, root, rev string) (revisionTree, error) {
	res, err := vcs.Resolve(ctx, root, "", types.VCSOptions{})
	if err != nil {
		return revisionTree{}, fmt.Errorf("the authority %.12s is unreadable: %w", rev, err)
	}
	if res.VCS == nil {
		return revisionTree{}, fmt.Errorf("the authority %.12s is unreadable: %s is under no version control", rev, root)
	}
	lister, ok := res.VCS.(types.RevisionLister)
	if !ok {
		return revisionTree{}, fmt.Errorf("the authority %.12s is unreadable: %s cannot list a revision's files", rev, res.VCS.Name())
	}
	tree := revisionTree{RevisionFileReader: res.VCS, RevisionLister: lister, rev: rev}
	if opener, ok := res.VCS.(vcs.ObjectBatchOpener); ok {
		// Without a batch each file is read on its own: slower, same answer.
		if batch, err := opener.OpenObjectBatch(ctx, root, rev); err == nil {
			tree.batch = batch
		}
	}
	return tree, nil
}

// errNotCheckoutBinary is the load failure of a judge that is not ./magus.
var errNotCheckoutBinary = errors.New("the judging magus is neither this checkout's ./magus nor built from its contract")

// foreignJudge reports a binary that is not root's ./magus, in a checkout
// of magus, built from another contract than root carries. One whose
// contract matches judges as root's own would. No lease has resolved yet,
// so the working tree is what root carries.
func foreignJudge(root, binary string) bool {
	if root == "" || binary == "" || ownBootstrapLine(root) == "" {
		return false
	}
	judge, errJudge := os.Stat(binary)
	own, errOwn := os.Stat(filepath.Join(root, "magus"))
	if errJudge == nil && errOwn == nil && os.SameFile(judge, own) {
		return false
	}
	return differs(contract.Check(root))
}

// ForeignJudgeDeps drops every rule from deps when binary is not root's own
// ./magus. PATH magus then answers only "bootstrap ./magus".
func ForeignJudgeDeps(deps Dependencies, root, binary string) Dependencies {
	if !foreignJudge(root, binary) {
		return deps
	}
	deps.LoadFailure = errNotCheckoutBinary
	deps.ShellRules, deps.Builtins = nil, nil
	deps.SpawnRule, deps.ApprovedSpawnRule = nil, nil
	deps.CommandRule, deps.ApprovedCommandRule = nil, nil
	deps.WriteRule, deps.ApprovedWriteRule = nil, nil
	deps.StopRule, deps.ApprovedStopRule = nil, nil
	deps.StepRule, deps.ApprovedStepRule = nil, nil
	return deps
}

// readOnlyLine reports a shell line that changes nothing: every program it runs reads,
// in a command substitution too, and no redirect writes a file. A line it cannot prove
// read-only is not one, so a stale binary errs toward refusing.
func readOnlyLine(command string, d Dialect) bool {
	return lineWithin(command, d, magusReadOnly)
}

// scoutLine is readOnlyLine for a read-only scout, which may also record its work.
func scoutLine(command string, d Dialect) bool {
	return lineWithin(command, d, func(args []string) bool { return magusReadOnly(args) || scoutRecord(args) })
}

// exitLine is readOnlyLine for a holder ending its own row with `magus job exit
// <lease>`, which writes only that row.
func exitLine(command string, d Dialect, lease string) bool {
	return lineWithin(command, d, func(args []string) bool {
		words := magusSubcommandWords(args)
		return magusReadOnly(args) || (len(words) == 3 && words[0] == "job" && words[1] == "exit" && words[2] == lease)
	})
}

// lineWithin reports a line that changes nothing beyond the magus invocations magusAllowed
// passes.
func lineWithin(command string, d Dialect, magusAllowed func(args []string) bool) bool {
	return lineWithinInvocations(command, d, func(c hint.Invocation, dynamic bool) bool {
		return readOnlyInvocation(c, dynamic, magusAllowed)
	})
}

func lineWithinInvocations(command string, d Dialect, allowed func(hint.Invocation, bool) bool) bool {
	f, err := parseFile(command, d)
	if err != nil {
		return false
	}
	ok := true
	syntax.Walk(f, func(n syntax.Node) bool {
		if !ok {
			return false
		}
		switch n := n.(type) {
		case *syntax.ProcSubst, *syntax.FuncDecl, *syntax.CoprocClause:
			ok = false
		case *syntax.Stmt:
			if n.Background || n.Coprocess || !readOnlyRedirects(n.Redirs) {
				ok = false
			}
		case *syntax.CallExpr:
			if len(n.Args) == 0 {
				return true
			}
			words := literalWords(n.Args)
			for _, inv := range peelWrappers(words, d) {
				if !allowed(inv, dynamicArgs(n)) {
					ok = false
				}
			}
		}
		return ok
	})
	return ok
}

// dynamicArgs reports a call with an argument whose value a parameter or substitution
// supplies, so its flags are unknown. A substitution printing only object names
// supplies no flag.
func dynamicArgs(call *syntax.CallExpr) bool {
	return slices.ContainsFunc(call.Args[1:], func(w *syntax.Word) bool { return !flagFreeParts(w.Parts) })
}

// flagFreeParts reports word parts that cannot spell a flag: text known without
// running anything, or a substitution printing only object names.
func flagFreeParts(parts []syntax.WordPart) bool {
	return !slices.ContainsFunc(parts, func(p syntax.WordPart) bool {
		switch p := p.(type) {
		case *syntax.CmdSubst:
			return !printsObjectNames(p)
		case *syntax.DblQuoted:
			return !flagFreeParts(p.Parts)
		}
		return !staticParts([]syntax.WordPart{p})
	})
}

// printsObjectNames reports a substitution running only `git merge-base`, which prints
// commit names, and a commit name never starts with a dash.
func printsObjectNames(cs *syntax.CmdSubst) bool {
	if len(cs.Stmts) != 1 || len(cs.Stmts[0].Redirs) != 0 {
		return false
	}
	call, ok := cs.Stmts[0].Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 || dynamicArgs(call) {
		return false
	}
	words := literalWords(call.Args)
	g := parseGit(words[1:])
	return path.Base(words[0]) == "git" && g.alias == "" && g.sub == "merge-base"
}

// staticParts reports word parts whose text is known without running anything.
func staticParts(parts []syntax.WordPart) bool {
	for _, p := range parts {
		switch p := p.(type) {
		case *syntax.Lit, *syntax.SglQuoted:
		case *syntax.DblQuoted:
			if !staticParts(p.Parts) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// readOnlyRedirects reports redirects that read, or write only to /dev/null or another
// descriptor.
func readOnlyRedirects(rs []*syntax.Redirect) bool {
	for _, r := range rs {
		if writesToFile(r.Op) && !duplicatesDescriptor(r) && redirectWord(r) != "/dev/null" {
			return false
		}
	}
	return true
}

// readOnlyPrograms are the programs that read and cannot be told to write by a flag.
var readOnlyPrograms = map[string]bool{
	"ls": true, "cat": true, "head": true, "tail": true, "wc": true, "pwd": true, "echo": true,
	"printf": true, "true": true, "false": true, "test": true, "[": true, ":": true,
	"grep": true, "egrep": true, "fgrep": true, "rg": true, "fd": true, "diff": true, "cmp": true,
	"stat": true, "file": true, "which": true, "type": true, "basename": true, "dirname": true,
	"realpath": true, "readlink": true, "date": true, "uname": true, "whoami": true, "id": true,
	"hostname": true, "tree": true, "du": true, "df": true, "uniq": true, "cut": true, "tr": true,
	"nl": true, "column": true, "jq": true, "yq": true, "od": true, "xxd": true, "md5sum": true,
	"shasum": true, "sha256sum": true, "cksum": true, "printenv": true, "seq": true, "sleep": true,
	"cd": true, "pushd": true, "popd": true, "read": true,
}

// readOnlyInvocation reports one program run that changes nothing. dynamic is whether an
// argument is computed, which rules out the programs whose flags decide whether they write.
// magusAllowed judges a magus invocation.
func readOnlyInvocation(c hint.Invocation, dynamic bool, magusAllowed func(args []string) bool) bool {
	switch name := c.Name; {
	case readOnlyPrograms[name]:
		return true
	case dynamic:
		return false
	case name == "sed":
		return !rewritesInPlace(c)
	case name == "awk" || name == "gawk" || name == "mawk" || name == "nawk":
		return awkReadOnly(c.Args)
	case name == "sort":
		return !slices.ContainsFunc(c.Args, func(a string) bool { return a == "-o" || strings.HasPrefix(a, "--output") })
	case name == "find":
		return !slices.ContainsFunc(c.Args, func(a string) bool {
			return slices.Contains([]string{"-delete", "-fprint", "-fprintf", "-fls", "-fprint0", "-ok", "-okdir"}, a)
		})
	case name == "git":
		return gitReadOnly(c)
	case name == "hg" || name == "sl" || name == "jj":
		sub, _ := vcsSubcommand(c)
		return slices.Contains([]string{"status", "st", "diff", "log", "show", "summary", "root", "identify", "id", "files"}, sub)
	case name == "gh":
		return ghReadOnly(c.Args)
	case name == "magus":
		return magusAllowed(c.Args)
	}
	return false
}

// awkReadOnly reports an awk run whose program is on the line and cannot write: no program
// file, no flag beyond -F and -v, and no redirect, pipe or system() in the program. A `>`
// comparison reads as a redirect here, which errs toward refusing.
func awkReadOnly(args []string) bool {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-F" || a == "-v":
			i++
		case strings.HasPrefix(a, "-F") || strings.HasPrefix(a, "-v"):
		case a == "--":
			return i+1 < len(args) && awkProgramReadOnly(args[i+1])
		case strings.HasPrefix(a, "-"):
			return false
		default:
			return awkProgramReadOnly(a)
		}
	}
	return false
}

func awkProgramReadOnly(program string) bool {
	return !strings.ContainsAny(program, ">|") && !strings.Contains(program, "system")
}

// gitReadSubcommands read a repository and take no flag that writes one, bar --output,
// which gitReadOnly checks.
var gitReadSubcommands = []string{
	"status", "diff", "log", "show", "rev-parse", "rev-list", "ls-files", "ls-tree", "ls-remote",
	"blame", "describe", "shortlog", "cat-file", "merge-base", "name-rev", "show-ref", "for-each-ref",
	"diff-tree", "diff-index", "diff-files", "grep", "count-objects", "check-ignore", "whatchanged",
	"version", "help",
}

// gitReadOnly reports a git command that reads. An alias defined on the line can run any
// verb, so it never does.
func gitReadOnly(c hint.Invocation) bool {
	if parseGit(c.Args).alias != "" {
		return false
	}
	sub, rest := vcsSubcommand(c)
	has := func(flags ...string) bool {
		return slices.ContainsFunc(rest, func(a string) bool {
			name, _, _ := strings.Cut(a, "=")
			return slices.Contains(flags, name)
		})
	}
	switch {
	case slices.Contains(gitReadSubcommands, sub):
		return !has("--output")
	case sub == "branch":
		return !has("-d", "-D", "-m", "-M", "-c", "-C", "--delete", "--move", "--copy", "-f", "--force",
			"-u", "--set-upstream-to", "--unset-upstream", "--edit-description") &&
			(len(rest) == 0 || has("-a", "-r", "-l", "--list", "-v", "-vv", "--show-current", "--contains", "--merged", "--no-merged"))
	case sub == "tag":
		return !has("-d", "-a", "-s", "-m", "-f", "--delete", "--force") && (len(rest) == 0 || has("-l", "--list"))
	case sub == "stash":
		return len(rest) > 0 && (rest[0] == "list" || rest[0] == "show")
	case sub == "worktree":
		return len(rest) > 0 && rest[0] == "list"
	case sub == "remote":
		return len(rest) == 0 || rest[0] == "-v" || rest[0] == "show" || rest[0] == "get-url"
	case sub == "config":
		return has("--get", "--get-all", "--get-regexp", "--list", "-l") && !has("--unset", "--unset-all", "--add", "--replace-all")
	case sub == "reflog":
		return len(rest) == 0 || rest[0] == "show"
	}
	return false
}

// ghReadOnly reports a GitHub CLI command that views or lists.
func ghReadOnly(args []string) bool {
	var words []string
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			words = append(words, a)
		}
	}
	if len(words) < 2 {
		return false
	}
	switch words[0] {
	case "pr", "issue", "run", "release", "repo", "workflow", "label":
		return slices.Contains([]string{"view", "list", "diff", "checks", "status"}, words[1])
	case "auth":
		return words[1] == "status"
	}
	return false
}

// magusReadOnly reports a magus invocation that reads: a help request, the global
// --dry-run, or an argv whose declared Effect is EffectRead.
func magusReadOnly(args []string) bool {
	if magusHelpRequest(args) || magusFlag(args, "dry-run") {
		return true
	}
	effect, ok := magusEffect(args)
	return ok && effect == command.EffectRead
}

// scoutRecord reports a magus invocation a read-only scout records its work with: `job
// exec` and `job exit` write only its own row, and `buzz --record` its probe's recording.
// A scout cannot finish without them, and a stale binary must not strand it.
func scoutRecord(args []string) bool {
	words := magusSubcommandWords(args)
	switch {
	case len(words) >= 2 && words[0] == "job":
		return words[1] == "exec" || words[1] == "exit"
	case len(words) >= 1 && words[0] == "buzz":
		return magusFlag(args, "record")
	}
	return false
}

// recoveryLine reports the line that gets a binary able to load this tree: the rebuild, the
// relink, or the bootstrap it falls back to, and for anyone the line that finishes or backs
// out of an interrupted cherry-pick, merge or rebase, or adds a worktree, since a tree left
// mid-pick links no binary at all. Each stands alone on its line. builds is whether the
// caller builds this checkout's binary: the root, or the checkout's integrator.
// Only it runs the rebuild target, the relink, the regenerate or the bootstrap,
// since any other leased build leaves a binary no row pins. The placement
// passes for any caller.
func recoveryLine(ctx context.Context, command string, d Dialect, lease string, builds bool, at location) bool {
	command = withoutLeaseExport(command, d)
	call, ok := soleCall(command, d)
	if !ok {
		return false
	}
	words := literalWords(call.Args)
	if vcsRecoveryLine(words) && onlyEditorAssigns(call.Assigns) {
		return true
	}
	if lease != "" && len(call.Assigns) == 0 && fastForward(hint.Invocation{Name: path.Base(words[0]), Args: words[1:]}) {
		return true
	}
	// denyCheckoutBootstrap still judges who may build which checkout.
	places := onlyBaggageAssigns(call.Assigns) && len(words) >= 3 && path.Base(words[0]) == "magus" && words[1] == "buzz" &&
		(words[2] == placementScriptAt(ctx, at.workspace) || words[2] == checkoutHook(at.workspace))
	if places {
		return true
	}
	workerOnly := lease != "" && !builds
	switch prog := path.Base(words[0]); {
	case workerOnly:
		return false
	case words[0] == "go":
		g, ok := readGoCall(hint.Invocation{Name: "go", Args: words[1:]})
		if !ok || !soleGoCommand(command, d) {
			return false
		}
		own := g.buildRoot(cmp.Or(at.dir, at.workspace)) == filepath.Clean(at.workspace)
		return (g.bootstrapsMagus() && bootstrapLine(command, d)) || (own && g.recoversMagus())
	case prog == "magus" && len(call.Assigns) == 0:
		if r, ok := parseTargetRun(hint.Invocation{Name: "magus", Args: words[1:]}); ok {
			return runRelinks(at.declared().ix, r)
		}
	}
	return false
}

// withoutLeaseExport is command past a leading `export BAGGAGE=...`, the prefix
// edit-ungraded teaches. Any other command comes back unchanged.
func withoutLeaseExport(command string, d Dialect) string {
	f, err := parseFile(command, d)
	if err != nil || len(f.Stmts) == 0 {
		return command
	}
	first, rest := f.Stmts[0], f.Stmts[1:]
	if bin, ok := first.Cmd.(*syntax.BinaryCmd); ok && len(rest) == 0 && bin.Op == syntax.AndStmt {
		first, rest = bin.X, []*syntax.Stmt{bin.Y}
	}
	decl, ok := first.Cmd.(*syntax.DeclClause)
	if !ok || len(rest) != 1 || decl.Variant == nil || decl.Variant.Value != "export" || !onlyBaggageAssigns(decl.Args) {
		return command
	}
	var b strings.Builder
	if syntax.NewPrinter().Print(&b, rest[0]) != nil {
		return command
	}
	return b.String()
}

// onlyBaggageAssigns reports assignments setting nothing but the lease claim.
func onlyBaggageAssigns(assigns []*syntax.Assign) bool {
	return !slices.ContainsFunc(assigns, func(a *syntax.Assign) bool {
		return a.Name == nil || a.Name.Value != recorder.EnvBaggage
	})
}

// vcsRecoveryLine reports a line that is exactly a command the backend lists for moving
// a stopped operation on. A git line that picks more commits or adds a worktree counts too.
func vcsRecoveryLine(words []string) bool {
	if len(words) < 3 {
		return false
	}
	if len(words) == 3 {
		if oc, ok := operationCommand(hint.Invocation{Name: words[0], Args: words[1:]}); ok && slices.Equal(oc.Argv[1:], words[1:]) {
			return true
		}
	}
	if path.Base(words[0]) != "git" {
		return false
	}
	switch words[1] {
	case "cherry-pick":
		// Finishing a series: the rest of its commits are what make the tree build again.
		return !slices.ContainsFunc(words[2:], func(w string) bool {
			return strings.HasPrefix(w, "-") && w != "-x" && w != "--no-edit"
		})
	case "worktree":
		return words[2] == "add"
	}
	return false
}

// outsideAnyWorkspace reports a write that lands under no magus workspace: an agent's
// memory, a scratchpad, a temp file. No guard policy judges such a path, so a policy that
// does not load holds nothing back there.
func outsideAnyWorkspace(path string, at location) bool {
	target, placed := placePath(path, cmp.Or(at.dir, at.workspace), userHome())
	if !placed {
		return false
	}
	if rel, err := filepath.Rel(at.workspace, target); at.workspace == "" || err == nil && filepath.IsLocal(rel) {
		return false
	}
	for dir := filepath.Dir(target); ; dir = filepath.Dir(dir) {
		for _, marker := range []string{config.Filename, config.DottedFilename, "magusfile.buzz"} {
			if _, err := os.Lstat(filepath.Join(dir, marker)); err == nil {
				return false
			}
		}
		if dir == filepath.Dir(dir) {
			return true
		}
	}
}

// checkpointReset reports a `git reset --keep|--merge <rev>` alone on
// its line, where rev is a clean checkpoint a job row records.
// A ./magus was placed at that revision, so it loads.
// --hard stays the whole-tree rule's to refuse.
func checkpointReset(ctx context.Context, command string, d Dialect, at location) bool {
	call, ok := soleCall(command, d)
	if !ok || len(call.Assigns) > 0 {
		return false
	}
	words := literalWords(call.Args)
	if len(words) != 4 || path.Base(words[0]) != "git" || words[1] != "reset" ||
		(words[2] != "--keep" && words[2] != "--merge") || strings.HasPrefix(words[3], "-") {
		return false
	}
	root := cmp.Or(at.dir, at.workspace)
	if root == "" {
		return false
	}
	resolved, err := gitNames(ctx, root, "rev-parse", "--verify", "--quiet", words[3]+"^{commit}")
	if err != nil || len(resolved) != 1 {
		return false
	}
	rows, err := leaseRows(ctx, at)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(rows, func(r jobtypes.Job) bool {
		rev, digest := types.ParseCheckpointToken(r.Checkpoint)
		return digest == "" && len(rev) >= 7 && strings.HasPrefix(resolved[0], rev)
	})
}

// unpushedUndo reports a lone `git revert [--no-edit] <commit>` or
// `git reset --keep <commit>` that undoes only commits no remote holds.
// Those are the caller's own, so undoing one cannot lose shared work.
func unpushedUndo(ctx context.Context, command string, d Dialect, at location) bool {
	call, ok := soleCall(command, d)
	if !ok || len(call.Assigns) > 0 {
		return false
	}
	words := literalWords(call.Args)
	if len(words) < 3 || path.Base(words[0]) != "git" {
		return false
	}
	var rev string
	reset := false
	switch {
	case words[1] == "revert" && len(words) == 3:
		rev = words[2]
	case words[1] == "revert" && len(words) == 4 && words[2] == "--no-edit":
		rev = words[3]
	case words[1] == "reset" && len(words) == 4 && words[2] == "--keep":
		rev, reset = words[3], true
	default:
		return false
	}
	root := cmp.Or(at.dir, at.workspace)
	if root == "" || strings.HasPrefix(rev, "-") {
		return false
	}
	resolved, err := gitNames(ctx, root, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if err != nil || len(resolved) != 1 {
		return false
	}
	commit := resolved[0]
	if _, err := gitNames(ctx, root, "merge-base", "--is-ancestor", commit, "HEAD"); err != nil {
		return false
	}
	undone := commit + "^!"
	if reset {
		undone = commit + "..HEAD"
	}
	all, errAll := gitNames(ctx, root, "rev-list", undone)
	local, errLocal := gitNames(ctx, root, "rev-list", undone, "--not", "--remotes")
	return errAll == nil && errLocal == nil && len(all) > 0 && len(local) == len(all)
}

// onlyEditorAssigns reports an environment prefix that sets nothing but the editor git
// opens for a continued pick's message.
func onlyEditorAssigns(assigns []*syntax.Assign) bool {
	for _, a := range assigns {
		if a.Name == nil || (a.Name.Value != "GIT_EDITOR" && a.Name.Value != "GIT_SEQUENCE_EDITOR") {
			return false
		}
	}
	return true
}

// commandCall describes a shell line to denyUnloaded. A line is a change unless it proves
// read-only or is the fix; the verb it names is the gated one, if any. A read-only scout
// may also record its work, which reads its row from the job store.
func commandCall(ctx context.Context, in commandRuleInput, at location) judgedCall {
	call := judgedCall{
		seam: seamCommand, what: "this command", lease: in.lease, builds: in.lease == "",
		command: in.command, dialect: in.dialect, policyNote: runPolicyNote(in.command, at),
	}
	if !call.builds {
		role, _ := actingRole(ctx, at, in.lease, "")
		call.builds = role == types.AgentRoleIntegrator
	}
	if call.verb = gatedVerb(in.command, in.dialect); call.verb != "" {
		call.what, call.changes = call.verb, true
		return call
	}
	// A tool's line spells its op as an operand the tree reads as a path, so only the
	// tool's own classification says whether it reads.
	if in.mcpTool != "" {
		call.what = fmt.Sprintf("this call to the magus %s tool", in.mcpTool)
	}
	call.changes = !in.readOnly && (in.mcpTool != "" || !readOnlyLine(in.command, in.dialect)) && !recoveryLine(ctx, in.command, in.dialect, in.lease, call.builds, at) &&
		!writesOnlyOutside(in.command, in.dialect, cmp.Or(at.dir, at.workspace), at.workspace, userHome()) &&
		!checkpointReset(ctx, in.command, in.dialect, at) && !unpushedUndo(ctx, in.command, in.dialect, at) &&
		(in.lease != "" || !refreshesCheckout(ctx, in.command, at, nil))
	if call.changes && in.lease != "" && scoutLine(in.command, in.dialect) {
		_, row := actingRole(ctx, at, in.lease, "")
		call.changes = !row.ReadOnly
	}
	if call.changes && in.lease != "" && exitLine(in.command, in.dialect, in.lease) {
		call.changes = false
	}
	return call
}

// staleBinaryDenial is the deny for a call that changes state while the binary judging it
// cannot load the tree's guard policy for reason: the cause and the likeliest fix inline,
// the call, the failures and the fallbacks behind the ref.
func staleBinaryDenial(ctx context.Context, call judgedCall, cause unloadKind, failures []string, own bool, root string) denial {
	hasBinary := hasMagusBinary(root)
	fix := binaryRemedy(ctx, own, root, call.lease, call.builds)
	if cause == unloadNoBinary && own && !hasBinary && (call.lease == "" || call.builds) {
		fix = binaryFix{say: bootstrapSay(ownBootstrapLine(root), readyCheckoutLine(root))}
	}
	problem := "the magus judging this cannot load this workspace's guard policy"
	switch {
	case own && !hasBinary:
		problem = "this checkout has no ./magus to load its guard policy"
	case own && cause == unloadNoBinary:
		problem = "the magus judging this is not this checkout's ./magus and was built from another contract, so it cannot load its guard policy"
	case own:
		problem = "./magus was built from another contract than this tree carries and cannot load its guard policy"
	}
	if own && call.lease == "" {
		if behind, refresh, ok := mainRefreshFix(root, call.judge); ok {
			problem, fix.say = behind, refresh
		} else if row, ok := liveCheckoutRow(ctx, root); ok {
			fix = jobCheckoutFix(ctx, root, row)
		}
	}
	if ready := readyCheckoutLine(root); own && ready != "" && (call.lease == "" || call.builds) && missingGenerated(failures) {
		fix.say = fmt.Sprintf("a generated declaration the magusfile needs is missing, so no magus run can regenerate it; regenerate it with `%s`, alone on its line", ready)
	}
	var why strings.Builder
	why.WriteString(call.what + " changes state, and the guard policy that would judge it is not running:")
	for _, f := range failures {
		why.WriteString("\n  " + f)
	}
	why.WriteString("\nEdits, spawns, pushes and commands that change state wait until a magus loads the tree. " +
		"Reads, `git status` and the fix still run, and so do a holder's `magus job exit <its own job>` and a read-only scout's `magus job exec`, `magus job exit` and `magus buzz --record`. " +
		"So does getting the tree back to one a binary can be built from, each alone on its line: " +
		"`git cherry-pick`, `git merge`, `git rebase` or `git revert` with `--abort` or `--skip`, " +
		"`git cherry-pick <commit>...` to finish a series, `git worktree add`, and `git reset --keep <checkpoint>` to a revision a job row records as its checkpoint. " +
		"So do `git revert <commit>` and `git reset --keep <commit>` when every commit they undo is one no remote holds. " +
		"So do writes outside any workspace, such as memory or a scratchpad, by a file write or a shell redirect. " +
		"So does putting back a file the load error names as an import it cannot find: `git mv` onto it, `git restore` or `git checkout --` of it, or a write to it. " +
		"`git restore` and `git checkout --` also put back any other file the load error names.")
	if fix.why != "" {
		why.WriteString("\n" + fix.why)
	}
	if call.policyNote != "" {
		why.WriteString("\n" + call.policyNote)
	}
	return denial{Say: fmt.Sprintf("%s; %s.", problem, fix.say), Why: why.String()}
}

// missingGenerated reports a load failure naming an undefined type (BZZ1002)
// in a gen/ declaration file.
func missingGenerated(failures []string) bool {
	for _, f := range failures {
		if strings.Contains(f, "BZZ1002") && strings.Contains(f, "undefined type") {
			return true
		}
	}
	return false
}

// mainRefreshFix is the problem and fix in the main checkout at root when judge is its
// ./magus, built at a commit behind origin/HEAD. A main checkout holding changes is a
// person's to refresh. Another checkout carries its own ./magus.
func mainRefreshFix(root string, judge judgeIdentity) (problem, say string, ok bool) {
	ctx := context.Background()
	main := repositoryMainCheckout(root)
	bin := filepath.Join(main, "magus")
	if main == "" || canonicalPath(root) != canonicalPath(main) ||
		judge.commit == "" || judge.commit == "unknown" || !sameFile(judge.path, bin) {
		return "", "", false
	}
	tip, okTip := gitCommit(ctx, main, "refs/remotes/origin/HEAD")
	base, okBase := baseBranch(ctx, main)
	if !okTip || !okBase || strings.HasPrefix(tip, judge.commit) ||
		exec.CommandContext(ctx, "git", "-C", main, "merge-base", "--is-ancestor", judge.commit, tip).Run() != nil {
		return "", "", false
	}
	problem = fmt.Sprintf("%s, built at %.12s, is older than %s at %.12s and cannot load this tree", bin, judge.commit, base, tip)
	lines := fmt.Sprintf("`git -C %s pull --ff-only`, then `%s --root %s run go-build .`", main, bin, main)
	if !onBaseBranch(ctx, main) {
		lines = fmt.Sprintf("`git -C %s switch %s`, %s", main, base, lines)
	}
	dirty, err := exec.CommandContext(ctx, "git", "-C", main, "status", "--porcelain", "--untracked-files=no").Output()
	if err != nil || len(dirty) > 0 {
		return problem, fmt.Sprintf("%s holds changes, so a person refreshes it: commit or set them aside, then run %s", main, lines), true
	}
	return problem, fmt.Sprintf("refresh the main checkout with %s, each alone on its line", lines), true
}

// liveCheckoutRow is the live row whose fork-made checkout stands at root. With
// neither a pinned snapshot nor a location on ctx there is no store to read.
func liveCheckoutRow(ctx context.Context, root string) (jobtypes.Job, bool) {
	_, pinned := job.SnapshotFromContext(ctx)
	at, located := ctx.Value(locationKey{}).(location)
	if !pinned && !located {
		return jobtypes.Job{}, false
	}
	rows, err := leaseRows(ctx, at)
	if err != nil {
		return jobtypes.Job{}, false
	}
	for _, row := range rows {
		if row.State.Live() && row.Worktree.Standing() && samePath(row.Worktree.Root, root) {
			return row, true
		}
	}
	return jobtypes.Job{}, false
}

// jobCheckoutFix is the fix for row's checkout at root. A rebuild in place
// carries no pin, so the forking session places ./magus and the row is pinned.
func jobCheckoutFix(ctx context.Context, root string, row jobtypes.Job) binaryFix {
	say, why := placementFix(ctx, root, row, contractMoved(ctx, root, row))
	return binaryFix{say: fmt.Sprintf("for job %s's checkout, %s", row.ID, say), why: why, placeFor: row.ID, root: root}
}

// contractMoved reports a checkout at root whose working tree carries another
// contract than row's authority. A contract that does not read is false, so the
// copy and pin stay the fix.
func contractMoved(ctx context.Context, root string, row jobtypes.Job) bool {
	if row.Authority == "" {
		return false
	}
	authority, err := authorityContract(ctx, root, row.Authority)
	if err != nil {
		return false
	}
	tree, err := contract.Tree(root)
	return err == nil && tree != authority.Tree
}

// sameFile reports a and b one file on disk.
func sameFile(a, b string) bool {
	ai, errA := os.Stat(a)
	bi, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ai, bi)
}

// binaryFix is the fix for a binary that cannot load the tree: say is the likeliest one,
// carrying at most one command, and why the rationale and the fallbacks.
// A bootstrap also names the checkout hook it needs.
// placeFor is the lease whose checkout the main session places ./magus in,
// "" when the fix is not that.
type binaryFix struct{ say, why, placeFor, root string }

// next is the fix's command, served as the deny's next under rule.
func (f binaryFix) next(ctx context.Context, rule denyRuleName) []types.NextStep {
	if f.placeFor == "" {
		return nil
	}
	n, ok := placementNext(ctx, f.root, rule, f.placeFor)
	if !ok {
		return nil
	}
	return []types.NextStep{n}
}

// binaryRemedy is the fix for a binary that cannot load the tree at root, by who is asking.
// Only own, a checkout of magus itself, gets a line that builds ./cmd/magus;
// any other workspace is told to install a release.
func binaryRemedy(ctx context.Context, own bool, root, lease string, builds bool) binaryFix {
	if builds {
		lease = ""
	}
	hasBinary := hasMagusBinary(root)
	bootstrap := config.SourceCommand(root, "", "", true)
	switch {
	case lease != "" && own:
		fix := binaryFix{
			say:      fmt.Sprintf("ask the main session to place a ./magus that loads this workspace and pin it with `%s`", job.PinCommand(lease)),
			why:      onePerBase,
			placeFor: lease,
			root:     root,
		}
		if _, ok := placementArgv(ctx, root, lease); !ok {
			fix.why += "\n" + noPlacementScript
		}
		return fix
	case own && hasBinary:
		return binaryFix{
			say: fmt.Sprintf("rebuild and stamp ./magus with `%s`, alone on its line", bootstrap),
			why: rebuildWhy,
		}
	case lease != "":
		return binaryFix{
			say: "ask the main session to install a magus that loads this workspace",
			why: "The magus on this machine is not a worker's to replace.",
		}
	case own:
		return binaryFix{
			say: bootstrapSay(bootstrap, readyCheckoutLine(root)),
			why: "The bootstrap builds ./magus and nothing else. The checkout hook then installs every project's dependencies and every declared harness's tool rows, " +
				"and builds whatever else the hook declares, such as the graph and the symbol digest.",
		}
	}
	return binaryFix{
		say: fmt.Sprintf("install a magus that loads this workspace with `%s`", config.ReleaseCommand(config.RequiredVersionAt(root))),
		why: "If the error names a magusfile line instead, fix that line; `magus doctor` names the failure.",
	}
}

// bootstrapSay is the fix for a checkout with no ./magus. The build alone
// leaves the harness tool rows uninstalled, so the checkout hook follows it.
func bootstrapSay(bootstrap, ready string) string {
	return fmt.Sprintf("bootstrap ./magus with `%s`, then ready the checkout with `%s`, each alone on its line", bootstrap, ready)
}

// ownBootstrapLine is the line that builds a ./magus at the HEAD of root, a
// checkout of magus itself, "" for any other workspace.
func ownBootstrapLine(root string) string {
	if !ownSourceRoot(root) {
		return ""
	}
	return config.SourceCommand(root, "", "", true)
}

// readyCheckoutLine is the line that runs root's checkout hook after
// [ownBootstrapLine], "" when root declares none.
func readyCheckoutLine(root string) string {
	return config.ReadyCheckoutCommand(config.CheckoutHookAt(root))
}

// placementSituation is served by the script that places ./magus.
const placementSituation = hint.SituationRule + string(denyRuleStaleBinary)

// intoSituation is served by the script that builds ./magus in a job's checkout
// and pins it. Its checkout fact is the job's checkout, not the forking one.
const intoSituation = placementSituation + "/into"

// mainCheckout stands in for a path a worker's checkout does not know.
const mainCheckout = "<main checkout>"

// noPlacementScript is the denial for a workspace that declares no placement.
const noPlacementScript = "No script serves " + placementSituation + ", so no command places ./magus here. " +
	"Declare one in a workspace .buzz script with `final SERVES = [\"" + placementSituation +
	" -- --job {lease} --from {checkout}\"];` and run `magus graph build`."

// onePerBase is why a worker never builds magus.
const onePerBase = "There is one binary per base commit: the checkout's integrator builds ./magus once, in the landing checkout, " +
	"and the workspace's placement script copies it into a worker checkout whenever no Go build input differs. " +
	"A build per worker is two Go compiles each, and a fan-out runs a dozen at once."

// relinkWhy is why the relink is the one remedy for whoever builds ./magus.
const relinkWhy = "The relink loads no magusfile, so it runs while nothing loads the tree, and the binary it links embeds the tree's contract. " +
	"It links no go-build stamp, and the stale-binary rule reads an unstamped ./magus as stale, so the relinked binary then links itself again with the stamp hack/policy/stale.buzz computes. " +
	"That runs no target, so no generated output is rewritten; a stamp it cannot take fails the line and links nothing. " +
	"If the load error names a magusfile line instead, fix that line. " +
	"If it names generated code the tree's sources moved past, regenerate it with `go generate ./<package>`, alone on its line, then relink."

// rebuildWhy is why a stale ./magus in a checkout of magus is rebuilt in one
// line. A relink leaves an unstamped binary whose contract matches. The root's
// rule then refuses the go-build that stamps it.
const rebuildWhy = "The bootstrap compiles the tree's own sources, so the binary it runs carries the tree's contract and loads the magusfile, and its go-build relinks ./magus and stamps it in the same line. " +
	"If the load error names a magusfile line instead, fix that line. " +
	"If it names generated code the tree's sources moved past, regenerate it with `go generate ./<package>`, alone on its line, then rebuild."

// workerBuildVerdict is the verdict for a worker building magus. Its command is
// placementNext, served apart from it.
const workerBuildVerdict = "a worker does not build magus; ask the main session to place ./magus"

// placementNext places the main checkout's ./magus in lease's checkout.
// False when root's scripts index has no script for it.
func placementNext(ctx context.Context, root string, rule denyRuleName, lease string) (types.NextStep, bool) {
	argv, ok := placementArgv(ctx, root, lease)
	if !ok {
		return types.NextStep{}, false
	}
	return hint.NextForDenyRemedy(string(rule), argv, "copies the main checkout's ./magus into this checkout."), true
}

// placementArgv is placementNext's command, read from the scripts index.
func placementArgv(ctx context.Context, root, lease string) ([]string, bool) {
	facts := map[string]string{"lease": lease, "checkout": mainCheckout}
	argv, ok := hint.ServingScriptArgv(workspaceCacheDir(ctx, root), placementSituation, facts)
	if !ok {
		return nil, false
	}
	return append([]string{mainCheckout + "/magus"}, argv[1:]...), true
}

// placementScriptAt is the workspace-relative path of the script serving the
// placement, "" when none does.
func placementScriptAt(ctx context.Context, root string) string {
	argv, ok := placementArgv(ctx, root, "lease")
	if !ok {
		return ""
	}
	return argv[2]
}

// placementClause words the placement as a remedy, or names the missing script.
func placementClause(ctx context.Context, root, lease string) string {
	argv, ok := placementArgv(ctx, root, lease)
	if !ok {
		return noPlacementScript
	}
	return fmt.Sprintf("places it here with `%s`.", strings.Join(argv, " "))
}

// placesBinary reports whether n is lease's placement of ./magus.
func placesBinary(ctx context.Context, root string, n types.NextStep, lease string) bool {
	argv, ok := placementArgv(ctx, root, lease)
	return ok && lease != "" && slices.Equal(n.Argv, argv)
}

// soleCall is the line's call when it is one command and nothing else: no pipe, chain,
// redirect or subshell. Its environment prefix is left to the caller.
func soleCall(command string, d Dialect) (*syntax.CallExpr, bool) {
	f, err := parseFile(command, d)
	if err != nil || len(f.Stmts) != 1 {
		return nil, false
	}
	st := f.Stmts[0]
	call, ok := st.Cmd.(*syntax.CallExpr)
	if !ok || st.Negated || st.Background || st.Coprocess || len(st.Redirs) > 0 || len(call.Args) == 0 {
		return nil, false
	}
	return call, true
}

// replacesStaleMagus reports the line that gets at's workspace a current
// ./magus, alone on its line: a relinking target run, or the bootstrap.
// It holds while ./magus is absent or built from another contract than
// the working tree's, which is what the relink builds from.
func replacesStaleMagus(command string, at location) bool {
	root := at.workspace
	if root == "" || (hasMagusBinary(root) && !differs(contract.Check(root))) {
		return false
	}
	call, ok := soleCall(command, DialectBash)
	if !ok {
		return false
	}
	words := literalWords(call.Args)
	if len(words) == 0 {
		return false
	}
	if words[0] == "go" {
		g, ok := readGoCall(hint.Invocation{Name: "go", Args: words[1:]})
		return ok && g.bootstrapsMagus() && bootstrapLine(command, DialectBash)
	}
	if path.Base(words[0]) != "magus" || len(call.Assigns) > 0 {
		return false
	}
	r, ok := parseTargetRun(hint.Invocation{Name: "magus", Args: words[1:]})
	return ok && runRelinks(at.declared().ix, r)
}
