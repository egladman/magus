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
	"regexp"
	"slices"
	"strings"
	"sync"

	"mvdan.cc/sh/v3/syntax"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/contract"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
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
// or a checkout pinning this binary: the row's, else its store's. Others
// read the working tree.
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
	if store, ok := storeContract(ctx, at, row); ok && !store.Differs() {
		return store, nil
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
	if store, isStore := storeCheckout(row); ok && isStore {
		return storeRecovery(ctx, lease, revision, store)
	}
	if !ok || row.CheckoutRoot == "" {
		return denial{Say: fmt.Sprintf("Job %s uses another contract at %.12s; end it with %#q, or have an unleased orchestrator locate its checkout before changing it.", lease, revision, exit)}
	}
	return denial{
		Say: fmt.Sprintf("magus matches the working tree, but job %s uses another contract at %.12s; end it with %#q or have an unleased orchestrator reconcile it in %s.",
			lease, revision, exit, shellWord(row.CheckoutRoot)),
		Why: fmt.Sprintf("Its holder or an unleased orchestrator ends the job with %#q and waits on it with `./%s`; neither reads the tree at the job's authority. "+
			"In the registered checkout, inspect `git status --short` and confirm that the intended branch preserves the work. "+
			"If work continues, review the staged and working changes and verify the intended contract is committed on the intended branch. "+
			"Only then run `./magus job advance %s` in the registered checkout and verify its authority against HEAD. See docs/conventions.md#recovering-a-checkout-binary.",
			exit, hint.JobReap.With(shellWord(lease)), shellWord(lease)),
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

func (r revisionTree) ReadRevisionFile(ctx context.Context, root, rev, path string) (string, error) {
	if r.batch != nil && rev == r.rev {
		return r.batch.Read(path)
	}
	return r.RevisionFileReader.ReadRevisionFile(ctx, root, rev, path)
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
	deps.SessionRule, deps.ApprovedSessionRule = nil, nil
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
	if len(args) > 0 && args[0] == "api" {
		return ghAPIJobLogRead(args[1:])
	}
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

// ghAPIJobLogRead reports a gh api GET of one CI job's log or a run's job list. GitHub serves
// a job's log only through the API while its run goes, so refusing the read hides a red build.
func ghAPIJobLogRead(args []string) bool {
	var endpoint string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-X" || a == "--method":
			i++
			if i >= len(args) || args[i] != "GET" {
				return false
			}
		case a == "-XGET" || a == "--method=GET":
		case strings.HasPrefix(a, "-X") || strings.HasPrefix(a, "--method"):
			return false
		case strings.HasPrefix(a, "-f") || strings.HasPrefix(a, "-F") || strings.HasPrefix(a, "--field") ||
			strings.HasPrefix(a, "--raw-field") || strings.HasPrefix(a, "--input"):
			return false
		case a == "-H" || a == "--header" || a == "-q" || a == "--jq" || a == "-t" || a == "--template":
			i++
		case strings.HasPrefix(a, "-"):
		case endpoint != "":
			return false
		default:
			endpoint = a
		}
	}
	return ghJobLogEndpoint.MatchString(endpoint)
}

var ghJobLogEndpoint = regexp.MustCompile(`^/?repos/[^/?#]+/[^/?#]+/actions/(jobs/\d+/logs|runs/\d+/jobs)(\?[^#]*)?$`)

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

// recoveryLine reports a line that readies a binary for this tree, backs out
// of an interrupted pick, merge or rebase, or repairs a row unleased. builds
// says the caller builds this checkout's binary; only it rebuilds, bootstraps
// or installs.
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
	if lease == "" && len(call.Assigns) == 0 && rowRepair(words) {
		return true
	}
	if lease != "" && len(call.Assigns) == 0 && fastForward(hint.Invocation{Name: path.Base(words[0]), Args: words[1:]}) {
		return true
	}
	// denyCheckoutBootstrap still judges who may build which checkout.
	places := onlyBaggageAssigns(call.Assigns) && len(words) >= 3 && path.Base(words[0]) == "magus" && words[1] == "buzz" &&
		(words[2] == readPlacementScript(ctx, at.workspace) || words[2] == checkoutHook(at.workspace))
	if places {
		return true
	}
	workerOnly := lease != "" && !builds
	switch prog := path.Base(words[0]); {
	case workerOnly:
		return false
	case words[0] == "go":
		return freshBootstrap(command, d)
	case prog == "magus" && len(call.Assigns) == 0 && len(words) >= 3 && words[1] == "self" && words[2] == "update":
		return true
	case prog == "magus" && len(call.Assigns) == 0:
		if r, ok := parseTargetRun(hint.Invocation{Name: "magus", Args: words[1:]}); ok {
			return runRelinks(at.declared().ix, r)
		}
	}
	return false
}

// rowRepair reports a `magus job pin` or `magus job advance` line, the lines an
// unpinned checkout's refusal names. The job store's authorizer still decides
// who may run them, so passing them here refuses nothing less.
func rowRepair(words []string) bool {
	if len(words) == 0 || path.Base(words[0]) != "magus" {
		return false
	}
	ops := magusSubcommandWords(words[1:])
	return len(ops) >= 3 && ops[0] == "job" && (ops[1] == "pin" || ops[1] == "advance")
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

// picksCommits reports a lone `git cherry-pick` that applies commits, which is any but
// `--abort` or `--quit`. `--continue` and `--skip` go on to apply the rest of a series.
func picksCommits(command string, d Dialect) bool {
	call, ok := soleCall(withoutLeaseExport(command, d), d)
	if !ok {
		return false
	}
	words := literalWords(call.Args)
	return len(words) >= 3 && path.Base(words[0]) == "git" && words[1] == "cherry-pick" &&
		!slices.ContainsFunc(words[2:], func(w string) bool { return w == "--abort" || w == "--quit" })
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
	if own && (call.lease == "" || call.builds) && missingGenerated(failures) {
		fix.say = "a generated declaration the magusfile needs is missing, so no magus run can regenerate it; " + binaryRemedy(ctx, own, root, "", true).say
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
	say := fmt.Sprintf("%s; %s.", problem, fix.say)
	route, note := publishRoute(ctx, call, root)
	if route != "" {
		say += " " + route
	}
	if note != "" {
		why.WriteString("\n" + note)
	}
	return denial{Say: say, Why: why.String()}
}

// fullCommitID matches a SHA-1 or SHA-256 object name, which reads the same in every
// checkout of a repository.
var fullCommitID = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// publishRoute names a job checkout where the refused publish already passes. route is ""
// when none stands, and note says why. Both are "" for a call that could have none.
func publishRoute(ctx context.Context, call judgedCall, root string) (route, note string) {
	// A judge that is no checkout's own ./magus hands no call on.
	if call.seam != seamCommand || call.lease != "" || BinaryCheckout(call.judge.path) == "" {
		return "", ""
	}
	spell, ok := publishRespelling(call)
	if !ok {
		return "", ""
	}
	const unread = "Whether a job checkout could publish this cannot be read: %v."
	at, located := ctx.Value(locationKey{}).(location)
	if !located {
		return "", fmt.Sprintf(unread, "the call has no location, so no job store")
	}
	rows, err := leaseRows(ctx, at)
	if err != nil {
		return "", fmt.Sprintf(unread, err)
	}
	_, common, ok := gitCheckout(root)
	if !ok {
		return "", fmt.Sprintf(unread, root+" is in no git checkout")
	}
	store := jobs.NewStore(at.jobs())
	var failed error
	for _, row := range rows {
		if !row.State.Live() || !row.Worktree.Standing() || samePath(row.Worktree.Root, root) {
			continue
		}
		checkout := row.Worktree.Root
		own := CheckoutBinary(checkout, call.judge.path)
		if _, theirs, ok := gitCheckout(checkout); own == "" || !ok || canonicalPath(theirs) != canonicalPath(common) {
			continue
		}
		pin, err := store.PinRefusal(ctx, own)
		if err != nil {
			failed = err
			continue
		}
		if pin.Why != "" {
			continue
		}
		loads, err := binaryLoadsTree(ctx, checkout, own)
		if err != nil {
			failed = err
			continue
		}
		line, ok := spell(checkout)
		if !loads || !ok || !samePath(LineWorkspace(line, root), checkout) {
			continue
		}
		return fmt.Sprintf("To publish now, run %#q, which job %s's ./magus judges.", line, row.ID), ""
	}
	if failed != nil {
		return "", fmt.Sprintf(unread, failed)
	}
	return "", "No job checkout stands to publish this from: no live row of this repository pins a ./magus that loads its own tree."
}

// binaryLoadsTree reports whether bin carries the contract of the tree at checkout. A
// workspace that carries none has nothing for a binary to lag.
func binaryLoadsTree(ctx context.Context, checkout, bin string) (bool, error) {
	tree, err := contract.Tree(checkout)
	switch {
	case errors.Is(err, contract.ErrNotCarried):
		return true, nil
	case err != nil:
		return false, err
	}
	stamp, err := reportedStamp(ctx, bin)
	if err != nil {
		return false, fmt.Errorf("%s: %w", bin, err)
	}
	return stamp.Embedded.Contract == tree, nil
}

// publishRespelling returns how call's line is spelled to run from another checkout. ok is
// false unless the line is one publishing command whose commit reads the same there.
func publishRespelling(call judgedCall) (spell func(checkout string) (string, bool), ok bool) {
	sole, ok := soleCall(call.command, call.dialect)
	if !ok {
		return nil, false
	}
	found := publishingCalls(commandRuleInput{command: call.command, dialect: call.dialect}, "")
	if len(found) != 1 {
		return nil, false
	}
	inv := found[0].call.inv
	program, ok := literalArg(sole.Args[0].Parts)
	if !ok || program != inv.Name {
		return nil, false
	}
	switch {
	case isPRCreate(inv):
		heads, _, _ := ghOptions(inv.Args)
		// A relative body file would be read from the other checkout.
		relative := slices.ContainsFunc(flagValues(inv.Args, "F", "body-file"), func(f string) bool { return !filepath.IsAbs(f) })
		if len(heads) == 0 || slices.Contains(heads, "") || relative {
			return nil, false
		}
		return func(checkout string) (string, bool) {
			dir, ok := quoteArgv([]string{checkout})
			return fmt.Sprintf("cd %s && %s", dir, strings.TrimSpace(call.command)), ok
		}, true
	case program == "git":
		site, placed := placedPush(found[0].call)
		if !placed || vcsRelocates(program, inv.Args) || !fullCommitID.MatchString(site.rev) {
			return nil, false
		}
		end := int(sole.Args[0].End().Offset())
		return func(checkout string) (string, bool) {
			dir, ok := quoteArgv([]string{checkout})
			return strings.TrimSpace(fmt.Sprintf("%s -C %s%s", call.command[:end], dir, call.command[end:])), ok
		}, true
	}
	return nil, false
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

// mainRefreshFix is the problem and fix when judge is the main checkout's ./magus and
// both lag origin/HEAD. The fix moves the checkout; the next denial names the rebuild.
// A main checkout holding changes is a person's to refresh.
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
	onBase := onBaseBranch(ctx, main)
	if onBase && exec.CommandContext(ctx, "git", "-C", main, "merge-base", "--is-ancestor", tip, "HEAD").Run() == nil {
		return "", "", false
	}
	problem = fmt.Sprintf("%s, built at %.12s, is older than %s at %.12s and cannot load this tree", bin, judge.commit, base, tip)
	line := fmt.Sprintf("git -C %s pull --ff-only", main)
	if !onBase {
		line = fmt.Sprintf("git -C %s switch %s", main, base)
	}
	dirty, err := exec.CommandContext(ctx, "git", "-C", main, "status", "--porcelain", "--untracked-files=no").Output()
	if err != nil || len(dirty) > 0 {
		return problem, fmt.Sprintf("%s holds changes, so a person refreshes it: commit or set them aside, and run %#q", main, line), true
	}
	return problem, fmt.Sprintf("bring the main checkout to %s with %#q", base, line), true
}

// liveCheckoutRow is the live row whose fork-made checkout stands at root. With
// neither a pinned snapshot nor a location on ctx there is no store to read.
func liveCheckoutRow(ctx context.Context, root string) (jobtypes.Job, bool) {
	_, pinned := jobs.SnapshotFromContext(ctx)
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

// jobCheckoutFix is the fix for row's checkout at root: the forking session
// runs the checkout.bootstrap script there.
func jobCheckoutFix(ctx context.Context, root string, row jobtypes.Job) binaryFix {
	say := placementFix(ctx, root, row, contractMoved(ctx, root, row))
	return binaryFix{say: fmt.Sprintf("for job %s's checkout, %s", row.ID, say), why: onePerBase}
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
// carrying at most one command, and why the rationale. serve is the command served
// beside the deny, and does its effect.
type binaryFix struct {
	say, why string
	serve    []string
	does     string
}

// next is the fix's command, served as the deny's next under rule.
func (f binaryFix) next(_ context.Context, rule denyRuleName) []types.NextStep {
	if len(f.serve) == 0 {
		return nil
	}
	return []types.NextStep{hint.NextForDenyRemedy(string(rule), f.serve, f.does)}
}

// binaryRemedy is the fix for a binary that cannot load the tree at root: its
// checkout.bootstrap script, which refuses a tree holding changes. A moved job
// checkout or a changed root checkout gets a script that accepts one.
func binaryRemedy(ctx context.Context, _ bool, root, lease string, builds bool) binaryFix {
	unleased := lease == ""
	if builds {
		lease = ""
	}
	if row, ok := liveCheckoutRow(ctx, root); ok && contractMoved(ctx, root, row) {
		return movedCheckoutFix(ctx, root, row, unleased)
	}
	hook := config.CheckoutHookAt(root)
	if hook == "" {
		release := config.ReleaseCommand(config.RequiredVersionAt(root))
		if lease != "" {
			return binaryFix{
				say: fmt.Sprintf("this workspace declares no checkout.bootstrap script, so this falls back to a release, which the main session installs with %#q", release),
				why: "The magus on this machine is not a worker's to replace.",
			}
		}
		return binaryFix{
			say: fmt.Sprintf("this workspace declares no checkout.bootstrap script, so this falls back to installing a release with %#q", release),
			why: "If the error names a magusfile line instead, fix that line; `magus doctor` names the failure.",
		}
	}
	line := jobs.CheckoutBootstrap(hook, root)
	if exe, err := os.Executable(); err == nil {
		line = shellWord(exe) + strings.TrimPrefix(line, "./magus")
	}
	if lease != "" {
		return binaryFix{
			say: fmt.Sprintf("ask the main session to ready this checkout with its checkout.bootstrap script, %#q", line),
			why: onePerBase,
		}
	}
	fix := binaryFix{
		say: fmt.Sprintf("ready it with its checkout.bootstrap script, %#q", line),
		why: "The script builds a ./magus from the tree's own sources when the one there cannot load it, so the binary it places carries the tree's contract. " +
			"If the load error names a magusfile line instead, fix that line.",
	}
	dirty, known := holdsChanges(ctx, root)
	if !unleased || known && !dirty {
		return fix
	}
	// A session's binary takes a checkout's ./magus as its judge only on a clean
	// stamp. A build from the changes would lose a handed-on judge its seat.
	if !judgesAsOwn(root) || delegatedBy(ctx) != "" {
		fix.say += "; that script refuses a checkout holding changes, and a ./magus built from them would not judge in place of this one, " +
			"so a person commits or restores any changes first"
		return fix
	}
	argv, ok := recoverArgv(ctx, root)
	if !ok {
		if known {
			fix.say += fmt.Sprintf("; no script serves %s, so this falls back to that script, which may refuse a checkout holding changes", recoverSituation)
		}
		return fix
	}
	fix.say = fmt.Sprintf("place a ./magus built from its working tree, changes and all, with %#q", shellLine(argv))
	return fix
}

// judgesAsOwn reports whether this process runs root's own ./magus.
func judgesAsOwn(root string) bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	mine, errMine := os.Stat(exe)
	own, errOwn := os.Stat(filepath.Join(root, "magus"))
	return errMine == nil && errOwn == nil && os.SameFile(mine, own)
}

// movedCheckoutFix is the fix for row's checkout at root, whose contract moved off its
// authority's. Only an unleased session is served the line: the script refuses a lease.
func movedCheckoutFix(ctx context.Context, root string, row jobtypes.Job, unleased bool) binaryFix {
	fix := jobCheckoutFix(ctx, root, row)
	if argv, ok := intoArgv(ctx, root, row); ok && unleased {
		fix.serve, fix.does = argv, "builds ./magus in the job's checkout from its own tree, changes and all."
	}
	return fix
}

// intoSituation is served by the script that builds ./magus in a job's checkout from
// that checkout's own tree, on the main checkout's binary.
const intoSituation = placementSituation + "/into"

// recoverSituation is served by the script that places ./magus in a checkout from a
// working tree holding changes.
const recoverSituation = placementSituation + "/recover"

// intoArgv is intoSituation's command for row's checkout, read from the scripts index
// of the main checkout it runs in. False when no script serves it.
func intoArgv(ctx context.Context, root string, row jobtypes.Job) ([]string, bool) {
	target := cmp.Or(rowCheckout(row), root)
	main := repositoryMainCheckout(target)
	facts := map[string]string{"lease": row.ID, "checkout": target}
	argv, ok := hint.ServingScriptArgv(workspaceCacheDir(ctx, cmp.Or(main, root)), intoSituation, facts)
	if !ok {
		return nil, false
	}
	bin := mainCheckout + "/magus"
	if main != "" {
		bin = filepath.Join(main, "magus")
	}
	return append([]string{bin}, argv[1:]...), true
}

// recoverArgv is recoverSituation's command for root, run on the judging binary.
// False when root's scripts index has no script for it.
func recoverArgv(ctx context.Context, root string) ([]string, bool) {
	argv, ok := hint.ServingScriptArgv(workspaceCacheDir(ctx, root), recoverSituation, map[string]string{"checkout": root})
	if !ok {
		return nil, false
	}
	if exe, err := os.Executable(); err == nil {
		argv[0] = exe
	}
	return argv, true
}

// holdsChanges reports whether the checkout at root holds changes, untracked files
// included, as the checkout.bootstrap script counts them. known is false when git cannot say.
func holdsChanges(ctx context.Context, root string) (dirty, known bool) {
	out, err := exec.CommandContext(ctx, "git", "-C", root, "status", "--porcelain").Output()
	if err != nil {
		return false, false
	}
	return len(out) > 0, true
}

// ownBootstrapLine is the line that builds a ./magus at the HEAD of root, a
// checkout of magus itself, "" for any other workspace.
func ownBootstrapLine(root string) string {
	if !ownSourceRoot(root) {
		return ""
	}
	return config.SourceCommand(root, "", "", true)
}

// placementSituation is served by the script that places ./magus.
const placementSituation = hint.SituationRule + string(denyRuleStaleBinary)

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

// readPlacementScript is the workspace-relative path of the script serving the
// placement, "" when none does.
func readPlacementScript(ctx context.Context, root string) string {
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
	return fmt.Sprintf("places it here with %#q.", strings.Join(argv, " "))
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
		return freshBootstrap(command, DialectBash)
	}
	if path.Base(words[0]) != "magus" || len(call.Assigns) > 0 {
		return false
	}
	r, ok := parseTargetRun(hint.Invocation{Name: "magus", Args: words[1:]})
	return ok && runRelinks(at.declared().ix, r)
}
