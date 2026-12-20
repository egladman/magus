package guard

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/guard/builtin"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/verdict"
	"github.com/egladman/magus/project"
	"github.com/egladman/magus/std"
)

type placementKey struct{}

// CapturePlacement collects creations judged while resolving one splice.
// Call the returned function after a successful plan. Nothing is persisted.
func CapturePlacement(ctx context.Context, root, cacheDir string) (context.Context, func() []string) {
	var proposed []string
	collect := func(rel string) { proposed = append(proposed, rel) }
	return context.WithValue(ctx, placementKey{}, collect), func() []string {
		return placementAdvice(ctx, root, cacheDir, proposed)
	}
}

// Only an exact assignment to a running worker was considered at fork.
// A directory glob or an ended row says nothing about this proposal.
func advisePlacement(ctx context.Context, deps Dependencies, at location, row jobtypes.Job, name string, host bool, v *verdict.Judgment) {
	collect, _ := ctx.Value(placementKey{}).(func(string))
	if !host && collect == nil {
		return
	}
	if v.Decision != verdict.Defer && (v.Decision != verdict.Advise ||
		v.Rule != string(advisoryNewFile) && v.Rule != string(advisoryNewSourceDir)) {
		return
	}
	if s, _ := deps.setting(string(advisoryNewFile)); s.Decision == builtin.Off {
		return
	}
	rel, ok := workspaceRelativeFile(at.workspace, name)
	if !ok || !sourceDirectory(path.Dir(rel)) || row.State == jobtypes.StateRunning && slices.Contains(row.Paths.Write, rel) {
		return
	}
	if _, err := os.Lstat(filepath.Join(at.workspace, filepath.FromSlash(rel))); !os.IsNotExist(err) {
		return
	}
	if collect != nil {
		collect(rel)
		return
	}
	if v.Decision == verdict.Defer {
		v.Decision, v.Rule = verdict.Advise, string(advisoryNewFile)
	}
	text := placementAdvice(ctx, at.workspace, at.cacheDir, []string{rel})
	v.Context = strings.TrimSpace(fmt.Sprintf("%s\n\n%s", v.Context, text[0]))
}

func placementAdvice(ctx context.Context, root, cacheDir string, proposed []string) []string {
	if len(proposed) == 0 {
		return nil
	}
	// Fresh checks stamps across the whole workspace. Use the last build
	// as an example only and check the few named files against disk.
	index, _ := withinBudget(guardLookupBudget, func() *knowledge.GuardIndex {
		if cacheDir == "" {
			return nil
		}
		idx, _ := knowledge.ReadGuardIndex(cacheDir, root)
		return idx
	})
	const shown = 3
	var out []string
	for _, rel := range proposed[:min(len(proposed), shown)] {
		out = append(out, placementExample(ctx, root, rel, index))
	}
	if len(proposed) > shown {
		out = append(out, fmt.Sprintf("%d more proposed files not shown.", len(proposed)-shown))
	}
	return out
}

func placementExample(ctx context.Context, root, rel string, index *knowledge.GuardIndex) string {
	if index == nil {
		return fmt.Sprintf("Placement of %q is unknown. The guard index is unavailable. Run magus graph build.", rel)
	}
	visible := func(name string) bool {
		if !filepath.IsLocal(name) || !sourceDirectory(path.Dir(name)) {
			return false
		}
		abs := filepath.Join(root, filepath.FromSlash(name))
		if std.CheckRead(ctx, abs) != nil {
			return false
		}
		info, err := os.Lstat(abs)
		return err == nil && info.Mode().IsRegular()
	}
	file, owner, test := index.Nearby(path.Dir(rel))
	if !visible(file) {
		return fmt.Sprintf("Placement of %q is unknown. No nearby indexed example is available.", rel)
	}
	example := fmt.Sprintf("Before creating %q, compare %q from the last graph build", rel, file)
	if owner != "" {
		example += fmt.Sprintf(" (owner %q)", owner)
	}
	if !visible(test) {
		return example + ". Test coverage is unknown."
	}
	return example + fmt.Sprintf(" and its test %q. Check the existing assertion before adding a case.", test)
}

// sourceDirectory excludes data and ignored trees from both placement
// and naming advice. The root can hold a file without being a new boundary.
func sourceDirectory(dir string) bool {
	for _, seg := range strings.Split(dir, "/") {
		if seg != "" && seg != "." && (project.IsIgnoreDir(seg) || slices.Contains(fixtureDirs, seg)) {
			return false
		}
	}
	return true
}

// siblingsShown bounds the list. A directory of 70 files says what it has to say about
// its own convention in the first dozen names.
const siblingsShown = 12

// nameSeps are the separators a filename uses to carry a word before the rest of the
// name. A dot is not one of them: `guard.test.ts` is a test twin, not a variant.
var nameSeps = []string{"_", "-"}

// adviseNewFileName fires when a write would CREATE a file in a directory that already
// holds files, or "" when it would not.
//
// adviseNewSourceDir's sibling, one step earlier in the same trigger, and the two are
// mutually exclusive: that rule speaks when the directory is empty, which makes the
// write a new boundary, and this one when it is not, which makes it a new name inside a
// boundary whose conventions already exist.
//
// It SURFACES and does not JUDGE, and that is the whole design rather than modesty. A
// unit creating a file sees the file it came from and not the directory it is landing
// in, so the names already there are the fact it is missing; "that name is unidiomatic"
// is an opinion with no bound on how often it is wrong.
//
// A STUTTER CLAIM was built here and REMOVED, and it is worth saying why so nobody
// rebuilds it. It flagged a name repeating its directory, held unless no sibling carried
// the shape. That predicate cannot separate the two cases it must: `guard_thing.go` in
// internal/guard, which is the defect 484c72310 swept when it renamed 26 files, and
// `go-build.buzz` in spells/examples/go, which is the spell-op naming formula. Both are
// the directory's word plus a discriminator, in a directory where a sibling already
// carries the shape. Telling them apart needs a hardcoded token list, which is what
// adviseNewSourceDir's doc argues against, and holding the claim instead made it silent
// in the one package that proves the defect is real. Silence a reader cannot distinguish
// from approval is worse than no rule at all.
//
// FIRING POLICY: once per session, enrolled as advisoryNewFile. Creating files is
// ordinary work, so an ungated rule would arrive dozens of times in a session where
// adviseNewSourceDir arrives once or never. The lesson is standing rather than
// per-file, and a reader who has it can run ls. No brief on the repeat, because this
// reports a condition and carries no command to run.
//
// THE WRONG-FIRING CASE: a name that was DERIVED rather than chosen. `dir_test.go`
// beside `dir.go` had no naming decision in it, so the list would buy nothing.
// derivedFromSibling suppresses those. The directory's EPONYMOUS file is excepted, since
// a name hung off the entry point (`guard_thing.go` in guard/) is one somebody picked
// rather than one the tree computed, and picking is what this rule speaks to.
//
// THE FLOOR: one firing per session, against a budget where fire-once recovered 52% of
// advisory bytes. The observable is the created path, since a session shown this and
// then writing a different basename took it. Below the 21% internal/hint/next.go
// measured for an unhinted breadcrumb it teaches nobody, and the answer then is to
// delete it rather than reword it.
func adviseNewFileName(root, path string) advice {
	clean := strings.TrimSpace(path)
	dir, ok := workspaceRelativeDir(root, clean)
	if !ok {
		return advice{}
	}
	if !filepath.IsAbs(clean) {
		clean = filepath.Join(root, clean)
	}
	if !sourceDirectory(dir) {
		return advice{}
	}
	// Runs BEFORE the write, so a file that is already there means an edit, and an edit
	// picks no name.
	if _, err := os.Stat(clean); err == nil {
		return advice{}
	}
	entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(dir)))
	if err != nil {
		return advice{} // an absent directory is adviseNewSourceDir's case; an unreadable one, nobody's
	}
	siblings := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			siblings = append(siblings, entry.Name())
		}
	}
	if len(siblings) == 0 {
		return advice{}
	}
	base := dir
	if i := strings.LastIndex(dir, "/"); i >= 0 {
		base = dir[i+1:]
	}
	name := filepath.Base(clean)
	if derivedFromSibling(strings.TrimSuffix(name, filepath.Ext(name)), base, siblings) {
		return advice{}
	}
	return newFileNameAdvice(dir, name, siblings)
}

// derivedFromSibling reports whether stem extends a sibling's name, the shape of a twin
// (`dir_test.go` beside `dir.go`) or a variant (`rusage_darwin.go` beside
// `rusage_unix.go`). The directory answered the naming question when it named the file
// this one hangs off.
//
// The eponymous sibling does not count. Every `guard_*.go` in guard/ extends `guard.go`
// by this test, and treating those as derived would suppress the rule on exactly the
// names a person chose rather than the tree computed.
func derivedFromSibling(stem, base string, siblings []string) bool {
	if stem == "" {
		return false
	}
	for _, sibling := range siblings {
		root := strings.TrimSuffix(sibling, filepath.Ext(sibling))
		if root == "" || root == base || root == stem {
			continue
		}
		for _, sep := range nameSeps {
			if strings.HasPrefix(stem, root+sep) {
				return true
			}
		}
	}
	return false
}

func newFileNameAdvice(dir, name string, siblings []string) advice {
	shown, more := siblings, ""
	if len(shown) > siblingsShown {
		shown = shown[:siblingsShown]
		more = fmt.Sprintf(", and %d more", len(siblings)-siblingsShown)
	}
	return advice{
		Say: fmt.Sprintf("magus workspace: this write CREATES `%s`, a NEW FILE in `%s`, which already holds %d:\n  %s%s\nName it against that list.",
			name, dir, len(siblings), strings.Join(shown, ", "), more),
		Why: "Name it against the list rather than by analogy with the file you came from. A unit that sees only its own working directory is how one tree ends up carrying two conventions for the same thing. The list is a fact and not a verdict: the convention is yours to read off it.",
	}
}
