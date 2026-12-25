package guard

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/buildinfo"
	"github.com/egladman/magus/internal/contract"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/internal/workspace"
	"github.com/egladman/magus/libs/clikit/exit"
	"github.com/egladman/magus/libs/clikit/output"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/types"
)

// takeDelegation marks ctx with the binary that handed this call on, if one
// did, and bounds it to the deadline that binary passed. Both variables leave
// this process's environment, so nothing it spawns, a daemon included, reads
// itself delegated.
func takeDelegation(ctx context.Context) (context.Context, context.CancelFunc, error) {
	by, deadline := os.Getenv(delegatedEnv), os.Getenv(HookDeadlineEnv)
	_ = os.Unsetenv(delegatedEnv)    // a constant name, so Unsetenv cannot fail
	_ = os.Unsetenv(HookDeadlineEnv) // a constant name, so Unsetenv cannot fail
	if by == "" {
		return ctx, func() {}, nil
	}
	return WithInheritedHookDeadline(context.WithValue(ctx, delegatedByKey{}, by), deadline)
}

// takeHookStamps keeps on ctx the start stamps the glue and a delegating magus left in
// the environment. It clears them there so nothing this process spawns reads them, and
// returns now as this process's start.
func takeHookStamps(ctx context.Context) (context.Context, time.Time) {
	started := time.Now()
	glue, shell := os.Getenv(hookStartedEnv), os.Getenv(hookShellStartedEnv)
	_ = os.Unsetenv(hookStartedEnv)      // a constant name, so Unsetenv cannot fail
	_ = os.Unsetenv(hookShellStartedEnv) // a constant name, so Unsetenv cannot fail
	return context.WithValue(ctx, hookStampsKey{}, hookStamps{glue: glue, started: started, before: phasesBeforeJudgment(glue, shell, started)}), started
}

type delegatedByKey struct{}

// delegatedBy is the binary that handed this call on, "" when none did.
func delegatedBy(ctx context.Context) string {
	by, _ := ctx.Value(delegatedByKey{}).(string)
	return by
}

// delegatedEnv marks a guard call one magus handed to the checkout's own ./magus, so that
// one judges instead of handing it on again.
const delegatedEnv = "__MAGUS_DELEGATED_BY"

// hookEvent is the part of a host's event that says where the call lands.
type hookEvent struct {
	Cwd       string `json:"cwd"`
	ToolInput struct {
		Command      string `json:"command"`
		Cmd          string `json:"cmd"`
		Workdir      string `json:"workdir"`
		FilePath     string `json:"file_path"`
		Path         string `json:"path"`
		NotebookPath string `json:"notebook_path"`
	} `json:"tool_input"`
}

// hookCallDir is the directory a host event's call lands in. That is a write's file, else
// the workspace a shell line runs in, else the shell tool's workdir, else the session's
// cwd. It is "" when the input names none.
func hookCallDir(input string) string {
	if !strings.HasPrefix(strings.TrimSpace(input), "{") {
		return ""
	}
	var ev hookEvent
	if json.Unmarshal([]byte(input), &ev) != nil {
		return ""
	}
	at := func(p string) string {
		if p == "" || filepath.IsAbs(p) || ev.Cwd == "" {
			return p
		}
		return filepath.Join(ev.Cwd, p)
	}
	for _, p := range []string{ev.ToolInput.FilePath, ev.ToolInput.NotebookPath, ev.ToolInput.Path} {
		if p != "" {
			return filepath.Dir(at(p))
		}
	}
	dir := ev.Cwd
	if ev.ToolInput.Workdir != "" {
		dir = at(ev.ToolInput.Workdir)
	}
	if root := LineWorkspace(cmp.Or(ev.ToolInput.Command, ev.ToolInput.Cmd), dir); root != "" {
		return root
	}
	return dir
}

// BinaryCheckout is the workspace root bin sits at, or "" when bin is not
// a checkout's own ./magus. The glue starts the session checkout's binary.
// The event's cwd is no anchor: a persisted cd or a workdir moves it.
func BinaryCheckout(bin string) string {
	dir := filepath.Dir(bin)
	root, err := workspace.FindRoot(dir)
	if err != nil || evalOrClean(root) != evalOrClean(dir) {
		return ""
	}
	return dir
}

// UnpinnedBinary says why the session may not hand a call to own, "" when it may.
// It may when a live row records own's hash. Where no row records it, an unheld
// checkout takes own by [unheldRefusal] and a held one by [heldRefusal]. It skips
// the sweep.
func (e HookEnv) UnpinnedBinary(ctx context.Context, own, session string) string {
	return e.unpinnedRefusal(ctx, own, session, buildinfo.Self())
}

// unpinnedRefusal is UnpinnedBinary judged as the build self.
func (e HookEnv) unpinnedRefusal(ctx context.Context, own, session string, self types.MagusBuild) string {
	store, err := e.OpenJobs(ctx, session)
	if err != nil {
		return fmt.Sprintf("the job store of %s, which pins every binary this hands a call to, did not open: %v", session, err)
	}
	pin, err := store.PinRefusal(ctx, own)
	if err != nil {
		return fmt.Sprintf("whether a job row pins it cannot be read: %v", err)
	}
	var refused string
	switch {
	case pin.Why == "":
		return ""
	case pin.Unheld:
		refused = unheldRefusal(ctx, own, session, self)
	case len(pin.Holders) > 0:
		refused = heldRefusal(ctx, own, session, self, pin.Holders)
	default:
		return pin.Why
	}
	if refused == "" {
		return ""
	}
	return fmt.Sprintf("%s, and %s", pin.Why, refused)
}

// unheldRefusal says why own may not judge in place of self, "" when it may. No
// worker picks a binary where no row works. Only a newer clean stamp takes over.
func unheldRefusal(ctx context.Context, own, session string, self types.MagusBuild) string {
	_, why := replacementStamp(ctx, own, session, self)
	return why
}

// heldRefusal is unheldRefusal for a checkout holders work in. own must also be
// go-build's clean stamp of a commit every holder's authority holds. Only the
// root and the integrator move an authority. A worker's commits sit past it.
func heldRefusal(ctx context.Context, own, session string, self types.MagusBuild, holders []job.Job) string {
	stamp, why := replacementStamp(ctx, own, session, self)
	switch {
	case why != "":
		return why
	case stamp.Version == "" || stamp.Version == buildinfo.UnknownVersion:
		return "go-build did not stamp it, so it names no commit it was built from"
	}
	checkout := filepath.Dir(own)
	var behind []string
	for _, r := range holders {
		if r.Authority == "" {
			return fmt.Sprintf("job %s carries no authority, so no commit there is the root's", r.ID)
		}
		if _, err := gitNames(ctx, checkout, "merge-base", "--is-ancestor", stamp.Commit, authorityRevision(r.Authority)); err != nil {
			behind = append(behind, r.ID)
		}
	}
	if len(behind) == 0 {
		return ""
	}
	held := fmt.Sprintf("it was built at %.12s, which the authority of job %s does not hold", stamp.Commit, strings.Join(behind, ", job "))
	if _, err := gitNames(ctx, checkout, "merge-base", "--is-ancestor", stamp.Commit, "HEAD"); err != nil {
		if line := ownBootstrapLine(checkout); line != "" {
			return fmt.Sprintf("%s, nor does the checkout's HEAD; rebuild it at HEAD with `%s`", held, line)
		}
		return held + ", nor does the checkout's HEAD"
	}
	// Over changes an advance records a commit-plus-digest authority, not HEAD.
	if dirty, known := holdsChanges(ctx, checkout); dirty || !known {
		return fmt.Sprintf("%s; the checkout may hold changes no commit records, and an advance would record them too, "+
			"so a person commits or restores them before the root advances the authority to the checkout's HEAD", held)
	}
	argv := slices.Concat([]string{filepath.Join(session, "magus"), "--root", checkout, "job", "advance"}, behind)
	if line, ok := quoteArgv(argv); ok {
		return fmt.Sprintf("%s; once the root has read the commits since, `%s` moves it to the checkout's HEAD", held, line)
	}
	return held
}

// replacementStamp is own's build stamp, and why own may not judge in place of
// self, "" when it may. It needs a clean stamp at a checkout root of this
// repository, newer than self or alone in loading its tree.
func replacementStamp(ctx context.Context, own, session string, self types.MagusBuild) (reportedBuild, string) {
	root, common, ok := gitCheckout(filepath.Dir(own))
	_, sessionCommon, sessionOK := gitCheckout(session)
	switch {
	case !ok || root != canonicalPath(filepath.Dir(own)):
		return reportedBuild{}, "its directory is no checkout's root"
	case !sessionOK || canonicalPath(common) != canonicalPath(sessionCommon):
		return reportedBuild{}, "its checkout is not of this session's repository"
	case self.Source == types.BuildSourceNone:
		return reportedBuild{}, "this binary carries no build stamp to compare it with"
	}
	stamp, err := reportedStamp(ctx, own)
	if err != nil {
		return reportedBuild{}, err.Error()
	}
	judge := self
	if loadsAlone(filepath.Dir(own), stamp.Embedded.Contract) {
		// A build date orders two binaries that both load the tree. An
		// unstamped judge keeps the clean-stamp checks and drops that order.
		judge = types.MagusBuild{}
	}
	if err := judge.AcceptsReplacement(stamp.stamp()); err != nil {
		return reportedBuild{}, fmt.Sprintf("this binary would not take it as its replacement: %v", err)
	}
	return stamp, ""
}

// loadsAlone reports a checkout whose tree carries embeds, the contract its own
// ./magus reports, while this binary embeds another. A digest that does not
// read is false, so the newer build decides.
func loadsAlone(checkout, embeds string) bool {
	tree, err := contract.Tree(checkout)
	if err != nil || embeds == "" || tree != embeds {
		return false
	}
	self, err := contract.Binary()
	return err == nil && self != tree
}

// stampTimeout bounds the version call, which spends the hook's own budget.
const stampTimeout = 2 * time.Second

// reportedBuild is what `magus version -o json` says of a build. Version is
// [buildinfo.UnknownVersion] when go-build linked none.
type reportedBuild struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	Dirty     bool   `json:"dirty"`
	BuildDate string `json:"build_date"`
	Embedded  struct {
		Contract string `json:"contract_sha256"`
	} `json:"embedded"`
}

func (b reportedBuild) stamp() types.BuildStamp {
	return types.BuildStamp{Commit: b.Commit, Dirty: b.Dirty, BuildDate: b.BuildDate}
}

// reportedStamp asks bin for its build stamp. The sentinel keeps bin from re-execing
// into another ./magus to answer.
func reportedStamp(ctx context.Context, bin string) (reportedBuild, error) {
	ctx, cancel := context.WithTimeout(ctx, stampTimeout)
	defer cancel()
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, "version", "-o", "json")
	cmd.Dir = filepath.Dir(bin)
	cmd.Env = append(os.Environ(), workspace.BootstrapExecSentinelVar+"=1")
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return reportedBuild{}, fmt.Errorf("it did not report its version: %w", err)
	}
	var stamp reportedBuild
	if err := json.Unmarshal(out.Bytes(), &stamp); err != nil {
		return reportedBuild{}, fmt.Errorf("it reported a version this binary cannot read: %w", err)
	}
	return stamp, nil
}

// evalOrClean is p with symlinks resolved, or p cleaned when they cannot be. Not realPath,
// which resolves the nearest existing ancestor instead.
func evalOrClean(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return filepath.Clean(p)
}

// CheckoutBinary is the ./magus of the workspace dir lies in, when it is executable and is
// not the binary at running; "" otherwise. A directory not created yet is judged by the
// nearest one that exists.
func CheckoutBinary(dir, running string) string {
	root := existingRoot(dir)
	if root == "" {
		return ""
	}
	own := filepath.Join(root, "magus")
	info, err := os.Stat(own)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return ""
	}
	if mine, err := os.Stat(running); err == nil && os.SameFile(info, mine) {
		return ""
	}
	return own
}

// existingRoot is the root of the workspace dir lies in, judged by its nearest existing
// ancestor, or "" when none holds one.
func existingRoot(dir string) string {
	for dir != "" {
		if _, err := os.Stat(dir); err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
	if dir == "" {
		return ""
	}
	root, err := workspace.FindRoot(dir)
	if err != nil {
		return ""
	}
	return root
}

// ownCallCheckout verifies that the call lands in a checkout running its own ./magus.
// A delegate must pin even a call already there. Its process can still be in the
// parent's workspace, and the delegation marker alone proves no destination.
func ownCallCheckout(input, running string, delegated bool) string {
	root := existingRoot(hookCallDir(input))
	if root == "" {
		return ""
	}
	var ev hookEvent
	if json.Unmarshal([]byte(input), &ev) != nil || !filepath.IsAbs(ev.Cwd) {
		return ""
	}
	if !delegated {
		if session := existingRoot(ev.Cwd); session != "" && samePath(session, root) {
			return ""
		}
	}
	own, errOwn := os.Stat(filepath.Join(root, "magus"))
	mine, errMine := os.Stat(running)
	if errOwn != nil || errMine != nil || !os.SameFile(own, mine) {
		return ""
	}
	return root
}

// delegateToCheckout hands a hook call to the ./magus of the checkout it lands
// in, when [HookEnv.UnpinnedBinary] allows it. An empty argv is declined: a bare
// ./magus prints its usage. On handled false this binary judges, and declined
// says why.
func (e HookEnv) delegateToCheckout(ctx context.Context, argv []string, input string, opts output.Options, out, errOut io.Writer) (handled bool, declined checkoutDecline, err error) {
	if delegatedBy(ctx) != "" {
		return false, checkoutDecline{}, nil
	}
	running, err := e.HookBinaryPath()
	if err != nil {
		slog.WarnContext(ctx, "this binary's own path is unknown, so it judges the call instead of handing it on",
			attr.Error(err), attr.Component("magus shell"))
		return false, checkoutDecline{}, nil
	}
	own := CheckoutBinary(hookCallDir(input), running)
	if own == "" {
		return false, checkoutDecline{}, nil
	}
	return e.delegate(ctx, running, own, argv, input, opts, out, errOut)
}

// delegate hands a hook call from running to own, the same way whichever
// checkout own was picked from.
func (e HookEnv) delegate(ctx context.Context, running, own string, argv []string, input string, opts output.Options, out, errOut io.Writer) (handled bool, declined checkoutDecline, err error) {
	decline := func(root, why string) checkoutDecline {
		d := checkoutDecline{root: root, note: fmt.Sprintf("Judged by %s, not by %s: %s.", running, own, why)}
		slog.WarnContext(ctx, d.note, attr.Component("magus shell"))
		return d
	}
	if len(argv) == 0 {
		return false, decline("", "the hook's command line was not handed to this binary, so it has nothing to forward"), nil
	}
	session := BinaryCheckout(running)
	if session == "" {
		return false, decline("", "this binary is no checkout's own ./magus, so it trusts no checkout's binary"), nil
	}
	// An unpinned root's rules are not loaded either: this binary judges the
	// call as it would one into a tree with no ./magus.
	if why := e.UnpinnedBinary(ctx, own, session); why != "" {
		return false, decline("", why), nil
	}
	// The sentinel keeps the delegate from re-execing into the ./magus of this process's
	// directory, which is the binary handing the call over.
	env := append(os.Environ(), fmt.Sprintf("%s=%s", delegatedEnv, running), workspace.BootstrapExecSentinelVar+"=1")
	end, err := RunDelegate(ctx, own, argv, env, strings.NewReader(input), out, errOut)
	switch end {
	case DelegateExited:
	case DelegateKilledUnanswered:
		verdict := verdict.Judgment{
			APIVersion: agent.GuardAPIVersion,
			Decision:   verdict.Deny,
			Reason:     fmt.Sprintf("%s was killed unanswered at the hook's deadline, so this call is blocked. Retry it.", own),
		}
		if werr := e.writeVerdict(out, opts, verdict); werr != nil {
			return true, checkoutDecline{}, werr
		}
		return true, checkoutDecline{}, verdictExit(errOut, opts, verdict)
	case DelegateKilledAnswering:
		// A second verdict after its bytes would garble the host's reply.
		return true, checkoutDecline{}, exit.Reported(guardDenyExitCode)
	}
	var exited *exec.ExitError
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay):
		// ErrWaitDelay: it exited 0, and a grandchild held its output open.
		return true, checkoutDecline{}, nil
	case errors.As(err, &exited):
		return true, checkoutDecline{}, exit.Reported(exited.ExitCode())
	}
	return false, decline(filepath.Dir(own), fmt.Sprintf("it did not start: %v", err)), nil
}

// checkoutDecline is a checkout whose own ./magus was passed over, and the note saying so.
type checkoutDecline struct{ root, note string }

// unloadableCheckout is root when this binary cannot load its guard policy, "" otherwise.
// The load costs a judgment only after its checkout's ./magus was passed over.
func (e HookEnv) unloadableCheckout(ctx context.Context, root string) string {
	if root == "" {
		return ""
	}
	if _, err := e.LoadRules(ctx, root); err == nil {
		return ""
	}
	return root
}

// saidOnce is note the first time this caller is told it, and "" after. A cache that cannot
// be resolved says it every time, since silence there would hide the judge for good.
func (e HookEnv) saidOnce(root string, req Request, note string) string {
	if note == "" {
		return ""
	}
	cache, err := e.CacheDir(root)(root)
	if err != nil {
		return note
	}
	who := hookAttribution{Host: req.Host, Form: req.Form, Session: req.Session, Window: req.Window}
	sum := sha256.Sum256([]byte(note))
	if hint.NewGate(cache, who.callerKey()).MarkFired(hint.MarkerKind("judged-by-" + hex.EncodeToString(sum[:8]))) {
		return ""
	}
	return note
}

// judgedBy appends note, which says which binary judged, to the verdict's text. A pass
// carries no text to append to.
func judgedBy(verdict verdict.Judgment, note string) verdict.Judgment {
	if note == "" {
		return verdict
	}
	switch verdict.Decision {
	case "deny", "ask":
		verdict.Reason = strings.TrimSpace(strings.Join([]string{verdict.Reason, note}, "\n"))
	case "advise":
		verdict.Context = strings.TrimSpace(strings.Join([]string{verdict.Context, note}, "\n"))
	}
	return verdict
}
