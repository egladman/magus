package guard

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egladman/magus/internal/agent"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/ward"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
)

// Unjudged is how a hook answers an event no guard policy could judge.
type Unjudged int

const (
	// unjudgedRefused refuses the event: every call but the repair, a read included.
	unjudgedRefused Unjudged = iota
	// unjudgedRepair lets the repair line run.
	unjudgedRepair
	// unjudgedStop lets an agent end its turn and says why nothing judged it. Ending
	// is the one act that leaves nothing unjudged behind, and refusing a stop sends
	// the agent back to work no rule can judge.
	unjudgedStop
)

// ExitCode is the hook's exit for u: 0 for the repair; 2 for a refusal, the code a
// `magus shell` deny exits with and the shipped wirings read as the host's block; and 1
// for a stop, the failure a host shows and does not block on.
func (u Unjudged) ExitCode() int {
	switch u {
	case unjudgedRepair:
		return 0
	case unjudgedStop:
		return 1
	case unjudgedRefused:
	}
	return 2
}

// hookEventWait bounds the read of an event no host closed, so a caller that left stdin
// open is answered rather than hung.
const hookEventWait = 2 * time.Second

// Decision is the `magus shell` verdict that carries u: a defer for the repair, an advise
// for a stop, whose reason reaches the agent as it ends, and a deny for a refusal.
func (u Unjudged) Decision() verdict.Decision {
	switch u {
	case unjudgedRepair:
		return verdict.Defer
	case unjudgedStop:
		return verdict.Advise
	case unjudgedRefused:
	}
	return verdict.Deny
}

// Rule is the rule a refusal names: stale-binary, the one a glue reads as "this magus
// cannot load the tree" and answers by asking the next binary. "" for any other answer.
func (u Unjudged) Rule() string {
	if u == unjudgedRefused {
		return string(denyRuleStaleBinary)
	}
	return ""
}

// UnjudgedHook is [UnjudgedEvent] for the event on r, read until r closes; an event r
// has not closed on within two seconds reads as empty.
func UnjudgedHook(root string, r io.Reader, cause error) (answer Unjudged, reason string) {
	return UnjudgedEvent(root, readHookEvent(r, hookEventWait), cause)
}

// ErrEmbeddedHookImport identifies a failed import in the hook shipped inside the executable.
var ErrEmbeddedHookImport = errors.New("the embedded hook could not load an import")

// FailedGlue answers a hook glue that stopped before writing its verdict, because cause
// stopped it: a script that is missing, does not compile, or failed while it ran. The
// event on r is answered as [UnjudgedEvent] answers it, and reason names cause, the
// rebuild and the hooks' reinstall. isHook is false, and nothing is answered, when r
// carries no host hook event and named is false: that is a script some other program
// piped into, whose failure is its own. named reports that the glue's argv names its host.
func FailedGlue(root string, r io.Reader, named bool, cause error) (answer Unjudged, reason string, isHook bool) {
	event := readHookEvent(r, hookEventWait)
	if !named && !hostHookEvent(event) {
		return unjudgedRefused, "", false
	}
	answer, reason = UnjudgedEvent(root, event, fmt.Errorf("its hook glue stopped before it answered: %w", cause))
	if reason != "" && !errors.Is(cause, ErrEmbeddedHookImport) {
		reason += fmt.Sprintf("\nRebuild magus, or reinstall the hooks with `%s` from your own terminal.", hint.AgentHarnessInstall)
	}
	return answer, reason, true
}

// HookStdin keeps every byte a glue reads from stdin, so a glue that fails before its
// verdict is answered from the event it was handed. A tee rather than a read up front,
// because a script piped a stream reads it as it comes.
type HookStdin struct {
	real *os.File
	pipe *os.File
	done chan struct{}
	mu   sync.Mutex
	read bytes.Buffer
}

// TeeHookStdin puts a HookStdin in front of os.Stdin, which it replaces for the rest of
// the process.
func TeeHookStdin() (*HookStdin, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	h := &HookStdin{real: os.Stdin, pipe: r, done: make(chan struct{})}
	go func() {
		defer close(h.done)
		defer w.Close()
		_, _ = io.Copy(w, io.TeeReader(h.real, h)) // a glue that stops reading closes its end; Event reads what is left
	}()
	os.Stdin = r
	return h, nil
}

func (h *HookStdin) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.read.Write(p)
}

// Event closes the glue's end of stdin and returns the whole event: what the glue read,
// then what it left. Call it once, after the glue is done.
func (h *HookStdin) Event() io.Reader {
	_ = h.pipe.Close() // only stops the tee; the glue is done with it
	select {
	case <-h.done:
	case <-time.After(hookEventWait):
	}
	h.mu.Lock()
	read := bytes.Clone(h.read.Bytes())
	h.mu.Unlock()
	return io.MultiReader(bytes.NewReader(read), h.real)
}

// hostHookEvent reports event as an envelope a host hands its hooks: one naming its
// hook event, or a stop.
func hostHookEvent(event string) bool {
	if _, stops := decodeStop(event); stops {
		return true
	}
	req, ok := decodeHookEnvelope(strings.TrimSpace(event), agent.ToolRows{})
	return ok && req.Who.Event != ""
}

// UnjudgedEvent answers a hook event that no guard policy can judge, because the magus
// asked could not load root: cause is why. It reads event as `magus shell` does, a host
// envelope keyed by field or a bare command line. A command equal to one of the
// workspace's repair lines, once trimmed, is the repair, and a stop event is a stop;
// every other event is refused, a read included. reason names cause and the repair, ""
// for the repair.
func UnjudgedEvent(root, event string, cause error) (answer Unjudged, reason string) {
	lines := repairLines(root)
	command, isCommand := unjudgedCommand(event)
	if isCommand && slices.Contains(lines, strings.TrimSpace(command)) {
		return unjudgedRepair, ""
	}
	quoted := make([]string, len(lines))
	for i, l := range lines {
		quoted[i] = fmt.Sprintf("`%s`", l)
	}
	repair := fmt.Sprintf("Until a magus loads this workspace only its repair runs, alone on its line: %s",
		strings.Join(quoted, " or "))
	if errors.Is(cause, ErrEmbeddedHookImport) {
		repair = embeddedHookRepair(root)
	}
	if _, stops := decodeStop(event); stops {
		return unjudgedStop, fmt.Sprintf("magus guard could not judge this stop, so it ends unjudged: %v\n%s", cause, repair)
	}
	return unjudgedRefused, fmt.Sprintf("magus guard could not judge this call, so it is refused: %v\n%s", cause, repair)
}

func embeddedHookRepair(root string) string {
	const why = "Reinstalling hook files cannot change the hook inside the binary. "
	if root != "" && ownSourceRoot(root) {
		return why + fmt.Sprintf("If you trust this checkout, rebuild without Buzz from your own terminal using `%s`. "+
			"If the import still fails, fix the hook source and regenerate the embedded files before rebuilding.", ward.RelinkAt(root))
	}
	return why + "From your own terminal, replace the magus executable used by the hook with a known-good build compatible with this workspace."
}

// repairLinesEnv carries root's repair lines, one per line, to the Buzz hook glue a started
// magus runs, which imports no magus module and so cannot ask. It sits outside MAGUS_*,
// magus's own settings.
const repairLinesEnv = "__MAGUS_REPAIR_LINES"

// repairRootEnv names the workspace root the lines in [repairLinesEnv] belong to, so a glue
// judging a call from another checkout knows they are not its repair.
const repairRootEnv = "__MAGUS_REPAIR_ROOT"

// ExportRepairLines hands root's repair lines and root itself to the glue this process
// runs, through __MAGUS_REPAIR_LINES and __MAGUS_REPAIR_ROOT.
func ExportRepairLines(root string) error {
	return errors.Join(os.Setenv(repairRootEnv, root), os.Setenv(repairLinesEnv, strings.Join(repairLines(root), "\n")))
}

// repairLines are the lines, each run alone, that get root a magus able to judge it, as
// the guard accepts them in root's state. Over a ./magus it refuses every fallback, which
// leaves the checkout.bootstrap hook, else a release.
func repairLines(root string) []string {
	release := config.ReleaseCommand(config.RequiredVersionAt(root))
	if root == "" {
		return []string{release}
	}
	hook := config.CheckoutHookAt(root)
	switch {
	case hasMagusBinary(root) && hook != "":
		return []string{jobs.CheckoutBootstrap(hook, root), config.ReadyCheckoutCommand(hook)}
	case hasMagusBinary(root):
		return []string{release}
	}
	lines := []string{release}
	if hook != "" {
		lines = append(lines, config.ReadyCheckoutCommand(hook))
	}
	return append(lines, fallbackLines(root)...)
}

// fallbackLines are root's checkout.fallback lines with each {checkout} set to root. Read
// leniently, they survive a magus.yaml key this binary predates, which loads no policy.
func fallbackLines(root string) []string {
	if root == "" {
		return nil
	}
	var lines []string
	for _, line := range config.CheckoutFallbackAt(root) {
		lines = append(lines, strings.ReplaceAll(line, "{checkout}", root))
	}
	return lines
}

// readHookEvent is what r holds once closed, or "" when it stays open past wait or
// fails: an empty event judges nothing, so it is refused.
func readHookEvent(r io.Reader, wait time.Duration) string {
	read := make(chan []byte, 1)
	go func() {
		b, err := io.ReadAll(r)
		if err != nil {
			b = nil
		}
		read <- b
	}()
	select {
	case b := <-read:
		return string(b)
	case <-time.After(wait):
		return ""
	}
}

// unjudgedCommand is the shell line event carries, false for a write, a read, a spawn,
// an MCP call or an event with nothing to judge. Text that is no envelope is the line.
func unjudgedCommand(event string) (string, bool) {
	req, ok := decodeHookEnvelope(event, agent.ToolRows{})
	if !ok {
		return event, strings.TrimSpace(event) != ""
	}
	if req.Value == "" || req.IsPath || req.IsSpawn || req.IsContinue || req.MCPTool != "" ||
		req.Read != "" || req.Enters || req.NothingToJudge {
		return "", false
	}
	return req.Value, true
}
