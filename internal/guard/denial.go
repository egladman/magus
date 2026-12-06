package guard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/recorder"
	"github.com/egladman/magus/types"
)

// How a catalogued deny is worded.
//
// Inline, a deny prints the verdict, one sentence naming the actual problem, then at most
// one next command and the ref holding the full verdict. The rationale and the rule's page
// live only in that stored verdict: the reader who declined the argument once is not
// persuaded by reading it again, and the ref is there for the reader who wants it, where
// its uptake is counted. A repeat within a session swaps the verdict for one line naming
// the rule and what it catches.
//
// "nothing ran" survives on both forms. Chained edits ahead of a denied command were
// re-run on the assumption that they had happened, and a repeat is exactly where a reader
// skims.

// ruleDocsBase points to the generated guard rule reference.
const ruleDocsBase = "https://eli.gladman.cc/magus/reference/rules/"

// verdictRefPrefix names a stored guard verdict in the shared ref namespace, beside out
// (a run's output) and mcp (an MCP payload).
const verdictRefPrefix = "grd"

// denial is a refusal in the two parts a rule words it in.
type denial struct {
	// Say is the verdict printed inline: one sentence naming the problem, carrying at
	// most one command.
	Say string
	// Why is the rationale, kept only in the stored full verdict.
	Why string
	// Next is the command that clears the refusal, served beside it when it passes the guard
	// for the acting lease.
	Next []types.NextStep
}

// refused reports whether the rule refused at all.
func (d denial) refused() bool { return d.Say != "" }

// full is the whole refusal, for a caller with nowhere to store the rationale.
func (d denial) full() string {
	if d.Why == "" {
		return d.Say
	}
	return fmt.Sprintf(`%s
%s`, d.Say, d.Why)
}

// verdictParts splits a reason into its verdict and its rationale. A rule that words its
// refusal as one string puts the verdict on its first line and the rationale after it, so
// that line is the verdict; a rule that sets why has already split it.
func verdictParts(reason, why string) denial {
	if why != "" {
		return denial{Say: reason, Why: why}
	}
	say, rest, _ := strings.Cut(reason, "\n")
	return denial{Say: say, Why: strings.TrimLeft(rest, "\n")}
}

// shapeDeny words a deny from rule for this session, returning the reason to show and the
// grd ref the full verdict is stored under. Every firing stores and cites one, the first
// included, so a reader can reopen any refusal it was shown, not only a repeated one.
//
// reason and why are the rule's verdict and rationale (see verdictParts). note is the
// nothing-ran line for the command, shown when the verdict did not already carry it. An
// advisory rule, or one neither the catalog lists nor a workspace named, keeps its whole
// reason inline: it has no page to cite and no one-line summary to repeat. A named
// workspace rule (workspace:<name>) has no generated page either, so its whole reason is
// the verdict, and its repeat summarizes it by the reason's first line.
//
// Every failure speaks in full. A firing that cannot store the verdict it points at would
// cite a ref that resolves to nothing, and a long reason beats a dead end. A preview, the
// dry run of a call, stores nothing by design: it shows what the call would, less the ref.
//
// remedy is the rule's own next, already graded for the acting lease. The stored verdict
// carries all of it with each command's why, and the inline text its first command alone,
// on every firing, since the command is what a reader acts on. It is returned as served,
// and nil for a rule with no page.
func shapeDeny(ctx context.Context, markers hint.Gate, rule, reason, why, note string, remedy []types.NextStep, preview bool, call deniedCall) (shown, ref string, served []types.NextStep) {
	// The tier, not the compiled default: a recoverable rule a workspace sets to deny
	// refuses with its page and remedy like any other deny.
	doc, catalogued := Rule(rule)
	if (!catalogued && !namedWorkspaceRule(rule)) || advisoryRule()[rule] {
		return denial{Say: reason, Why: why}.full(), "", nil
	}
	d, see, catches := denial{Say: reason, Why: why}, "", firstLine(reason)
	if catalogued {
		d, see, catches = verdictParts(reason, why), fmt.Sprintf(`
see: %s%s/`, ruleDocsBase, rule), doc.Catches
	}
	// A rule that already carried the note shows it once, after the verdict.
	if line := strings.TrimPrefix(note, "\n"); line != "" {
		d.Say = strings.TrimSpace(strings.Replace(d.Say, line, "", 1))
		d.Why = strings.TrimSpace(strings.Replace(d.Why, line, "", 1))
	}
	stored := d.Say + note
	if d.Why != "" {
		stored += "\n" + d.Why
	}
	if line := call.line(); line != "" {
		stored += "\n" + line
	}
	stored += strings.TrimSuffix(hint.Render(remedy, func(n types.NextStep) string { return n.Why }), "\n") + see
	command := ""
	if len(remedy) > 0 {
		command = strings.TrimSuffix(hint.Render(remedy[:1], func(types.NextStep) string { return "" }), "\n")
	}
	// A repeat is the same verdict and remedy for the same call from the same binary, note
	// aside. Anything else is worded in full.
	marker := hint.MarkerKind("deny-" + strings.ReplaceAll(fmt.Sprintf("%s-%s", rule, reasonDigest(fmt.Sprintf(`%s
%s
%s
%s
%s
%s`, d.Say, command, call.command, call.checkout, call.commit, binaryStamp()))), ":", "-"))
	if preview {
		return fmt.Sprintf("%s%s%s", d.Say, note, command), "", remedy
	}
	first := rule == string(advisoryUnfinished) || clockDenied(ctx) || !markers.MarkFired(marker)
	ref = storeVerdict(ctx, markers.CacheDir(), stored)
	if ref == "" {
		hint.AppendServedNext(markers.CacheDir(), remedy)
		return stored, "", remedy
	}
	next := hint.NextForDenial(ref)
	hint.AppendServedNext(markers.CacheDir(), append(slices.Clone(remedy), next))
	lead := d.Say
	// The glue reads a stale-binary deny's first line into its fallback trail, the only
	// place the cause and its relink reach the caller.
	if !first && rule != string(denyRuleStaleBinary) {
		lead = fmt.Sprintf("denied again [%s]: %s", rule, catches)
		// A host that names no subagent shares one firing across agents. A repair
		// worded into the verdict is then the line a new reader acts on.
		if said := firstLine(d.Say); command == "" && strings.Count(said, "`") >= 2 {
			lead = fmt.Sprintf("denied again [%s]: %s", rule, said)
		}
	}
	return fmt.Sprintf(`%s%s%s
details: %s`, lead, note, command, next.Run), ref, remedy
}

// storeVerdict stores a full verdict under cacheDir, and the primary checkout's cache dir
// when cacheDir is a linked worktree's, returning its ref or "". A hook stores from the
// session's checkout, and `magus query output` run from a worker's own checkout reads only
// that checkout's store and the primary's.
func storeVerdict(ctx context.Context, cacheDir, verdict string) string {
	ref := recorder.WritePayload(ctx, cacheDir, verdictRefPrefix, []byte(verdict)).Ref
	if ref == "" {
		return ""
	}
	if primary, ok := primaryCacheDir(cacheDir); ok {
		_ = recorder.WritePayload(ctx, primary, verdictRefPrefix, []byte(verdict))
	}
	return ref
}

// primaryCacheDir is cacheDir's counterpart in the primary checkout of its repository: the
// same path relative to that checkout's root. False when cacheDir is in the primary checkout
// already, in no git checkout, or outside its checkout's tree, where every checkout shares it.
func primaryCacheDir(cacheDir string) (string, bool) {
	if cacheDir == "" {
		return "", false
	}
	real := canonicalPath(cacheDir)
	root, common, ok := gitCheckout(real)
	if !ok || filepath.Base(common) != ".git" {
		return "", false
	}
	primary := filepath.Dir(common)
	rel, err := filepath.Rel(root, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || samePath(primary, root) {
		return "", false
	}
	return filepath.Join(primary, rel), true
}

// clockDenied reports a judgment whose deny describes the clock, not the call. A retry
// is judged fresh, so it is never a repeat and sets no marker.
func clockDenied(ctx context.Context) bool {
	log := judgmentPhases(ctx)
	_, unweighed := log.lapsedPhase(phaseUnverified)
	return log.lapseDenied() || unweighed
}

// deniedCall is the command a deny refused, the checkout it ran in and the commit it was
// judged at. Each call gets its own ref and its own repeat marker.
type deniedCall struct {
	command, checkout, commit string
}

// line names the call in a stored verdict, "" when there is nothing to name.
func (c deniedCall) line() string {
	switch {
	case c.command == "":
		return ""
	case c.commit == "":
		return fmt.Sprintf("refused: `%s`", elideCommand(c.command))
	}
	return fmt.Sprintf("refused: `%s` at %s", elideCommand(c.command), c.commit)
}

// namedWorkspaceRule reports whether rule is a workspace rule's own name rather than the
// seam an unnamed magus\guard.command, write or spawn answer reports under.
func namedWorkspaceRule(rule string) bool {
	name, ok := strings.CutPrefix(rule, workspaceShellPrefix)
	return ok && name != "" && rule != workspaceCommandRule && rule != workspaceWriteRule && rule != workspaceSpawnRule
}

// reasonDigest names a reason in a marker kind: short, filename-safe, and the same for
// the same text.
func reasonDigest(reason string) string {
	sum := sha256.Sum256([]byte(reason))
	return hex.EncodeToString(sum[:6])
}

// binaryStamp names the binary judging this call by its path and modification time, so a
// rebuild in place names a new one. "" when the executable cannot be read.
var binaryStamp = sync.OnceValue(func() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	info, err := os.Stat(exe)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%s@%s", exe, strconv.FormatInt(info.ModTime().UnixNano(), 10))
})

// firstLine is s up to its first newline, trimmed.
func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(line)
}

// advice is an advisory in the two parts shapeAdvice words it in.
type advice struct {
	// Say is printed inline: one sentence naming what to do and why, carrying at most
	// one command.
	Say string
	// Why is the rationale, kept only behind the ref.
	Why string
	// Key is the marker the advice is held under when that is narrower than its rule's
	// kind, such as one per target; empty for the rule's kind itself.
	Key hint.MarkerKind
}

// full is the whole advisory, for a caller with nowhere to store the rationale.
func (a advice) full() string { return denial{Say: a.Say, Why: a.Why}.full() }

// adviceVerdictID names the breadcrumb to an advisory's stored full text, so `magus
// session hints` counts its reads apart from deny-verdict.
const adviceVerdictID = "advice-verdict"

// shapeAdvice words an advisory the way shapeDeny words a deny: inline, each advisory's
// one-sentence verdict; behind a grd ref, the same verdicts with the rationale whys holds
// for each and the rule's page. text is what Judge put on the verdict, one advisory or
// several joined by a blank line, and whys is keyed on each one's verdict.
//
// An advisory with no rationale is printed as it is and stores nothing. That covers the
// brief a held advisory repeats with, and an advisory whose text is the answer it exists
// to deliver. A preview stores nothing, and a failed store prints everything.
func shapeAdvice(ctx context.Context, markers hint.Gate, rule, text string, whys map[string]string, preview bool) (shown, ref string) {
	parts := []string{text}
	if whys[text] == "" {
		parts = strings.Split(text, "\n\n")
	}
	stored := make([]string, len(parts))
	rationale := false
	for i, p := range parts {
		stored[i] = p
		if why := whys[p]; why != "" {
			stored[i], rationale = fmt.Sprintf(`%s
%s`, p, why), true
		}
	}
	if !rationale || preview {
		return text, ""
	}
	full := strings.Join(stored, "\n\n")
	if _, ok := Rule(rule); ok {
		full += fmt.Sprintf(`
see: %s%s/`, ruleDocsBase, rule)
	}
	ref = storeVerdict(ctx, markers.CacheDir(), full)
	if ref == "" {
		return full, ""
	}
	next := hint.NextForDenial(ref)
	next.ID, next.Why = adviceVerdictID, "the ref holds this advisory's rationale, which the inline text leaves out."
	hint.AppendServedNext(markers.CacheDir(), []types.NextStep{next})
	return fmt.Sprintf(`%s
details: %s`, text, next.Run), ref
}
