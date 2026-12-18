package unverified

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

// maxCommands is how many `magus run` lines a file names.
const maxCommands = 3

// The steps of a read, as a [jobs.CallClock] on ctx times them.
const (
	callResolve   = "unverified.resolve"
	callRange     = "unverified.range"
	callOpen      = "unverified.open"
	callRuns      = "unverified.runs"
	callIndex     = "unverified.index"
	callRevisions = "unverified.revisions"
	callIDs       = "unverified.ids"
	callverdict   = "unverified.proof"
)

// readInput is one read: a checkout and the revision to weigh in it.
type readInput struct {
	Driver types.VCSDriver
	// Root is the checkout's top level and Workspace the workspace root inside it.
	Root, Workspace string
	// Base is the ref the merge base is taken with, Revision the full id read.
	Base, Revision string
	// Declared is what the workspace declares, whose targets' inputs and outputs say what a
	// run read. Runs lists the repository's coverage lines. Both are called once, in the
	// order the report's unknown names them.
	Declared func(context.Context) (types.TargetPolicyIndex, error)
	Runs     func() ([]cache.Coverage, error)

	// Proven lists the revisions earlier reads found fully verified, and Remember records
	// one. Both are nil without a store, and the read then weighs every changed file.
	Proven   func() ([]verdict, error)
	Remember func(context.Context, verdict) error

	// Answered lists the comparisons earlier reads finished, and Keep records more. Both
	// are nil without a store.
	Answered func() ([]answer, error)
	Keep     func(context.Context, []answer) error
}

// weigh reads the files Revision changed since its merge base with Base against the runs
// of its checkout. It runs under ctx's deadline and, on the first step that fails or meets
// an ended ctx, answers Unknown naming that step, with Changed and Unverified empty.
func weigh(ctx context.Context, in readInput) types.UnverifiedReport {
	short := in.Revision[:min(len(in.Revision), 12)]
	unknown := func(step string, err error) types.UnverifiedReport {
		return types.UnverifiedReport{Revision: in.Revision, Base: in.Base, Unknown: fmt.Sprintf("%s: %v", step, err)}
	}
	step := fmt.Sprintf("the files `%s` changed since its merge base with `%s` are unread", short, in.Base)
	end := jobs.TimeCall(ctx, callRange)
	changed, err := in.Driver.RangeFiles(ctx, in.Root, in.Base, in.Revision, nil)
	end()
	if err != nil || ctx.Err() != nil {
		return unknown(step, cmp.Or(err, ctx.Err()))
	}
	slices.Sort(changed)
	changed = slices.Compact(changed)
	report := types.UnverifiedReport{Revision: in.Revision, Base: in.Base, Changed: changed}
	if len(changed) == 0 {
		return report
	}
	step = "the workspace's declarations are unread, so no target's inputs are known"
	end = jobs.TimeCall(ctx, callOpen)
	declared, err := in.Declared(ctx)
	end()
	if err != nil || ctx.Err() != nil {
		return unknown(step, cmp.Or(err, ctx.Err()))
	}
	step = "the proven revisions are unread"
	claims, err := claimsDigest(declared)
	if err != nil {
		return unknown(step, err)
	}
	narrowed, err := in.narrow(ctx, changed, claims)
	if err != nil || ctx.Err() != nil {
		return unknown(step, cmp.Or(err, ctx.Err()))
	}
	step = "the coverage store is unread"
	end = jobs.TimeCall(ctx, callRuns)
	runs, err := in.Runs()
	end()
	if err != nil || ctx.Err() != nil {
		return unknown(step, cmp.Or(err, ctx.Err()))
	}
	slices.SortStableFunc(runs, func(a, b cache.Coverage) int { return cmp.Compare(b.TimestampMs, a.TimestampMs) })
	end = jobs.TimeCall(ctx, callIndex)
	ev := newEvidence(in.Driver, realPath(in.Root), realPath(in.Workspace), declared, runs, in.Revision, changed)
	ev.recall, ev.keep = in.Answered, in.Keep
	end()
	step = fmt.Sprintf("comparing the runs' revisions with `%s`", short)
	if err := ev.readRevisions(ctx, narrowed.files); err != nil || ctx.Err() != nil {
		return unknown(step, cmp.Or(err, ctx.Err()))
	}
	for _, file := range narrowed.files {
		if !ev.covered(file) {
			report.Unverified = append(report.Unverified, types.UnverifiedFile{Path: file, Declared: ev.declares(file), Commands: ev.wouldCover(file)})
		}
	}
	report.Runs = ev.claimingRuns(narrowed.files, report.Unverified)
	if len(report.Unverified) == 0 && narrowed.mergeBase != "" && in.Remember != nil {
		proof := verdict{Workspace: workspaceKey(in.Root, in.Workspace), Revision: in.Revision, Base: narrowed.mergeBase, Claims: claims, TimestampMs: time.Now().UnixMilli()}
		if err := in.Remember(ctx, proof); err != nil {
			slog.WarnContext(ctx, "the proof of a fully verified read was not kept", slog.String("revision", in.Revision), slog.Any("error", err))
		}
	}
	return report
}

// Checkout is where a read happens: the checkout holding Dir, its workspace and the store
// its repository's runs record coverage in.
type Checkout struct {
	// Dir is any directory of the checkout, Workspace the workspace root and StoreDir the
	// repository's shared store. StoreDir is empty for a checkout no workspace holds,
	// which has recorded no run.
	Dir, Workspace, StoreDir string
	VCS                      types.VCSOptions
	// Recorded are runs kept outside the store, from [RecordedRuns]. They weigh as the
	// store's runs do.
	Recorded []cache.Coverage
	// Declared reads what the workspace declares, as readInput.Declared. A checkout no
	// workspace holds declares nothing, so every changed file is one no target reads.
	Declared func(context.Context) (types.TargetPolicyIndex, error)
}

// Open resolves c's version control and its top level, then reads revision there.
//
// A passing attempt covers a path only if its scoped inputs include the path and its
// content id matches the commit's. Every checkout of the repository shares the store, so
// a run counts for the same content in any of them.
func Open(ctx context.Context, c Checkout, revision string) types.UnverifiedReport {
	unknown := func(why string) types.UnverifiedReport {
		return types.UnverifiedReport{Revision: revision, Unknown: why}
	}
	end := jobs.TimeCall(ctx, callResolve)
	res, err := vcs.Resolve(ctx, c.Dir, "", c.VCS)
	if err != nil || res.VCS == nil {
		end()
		return unknown(fmt.Sprintf("no version control answers in `%s`: %s", c.Dir, cmp.Or(errorMessage(err), "version control is disabled")))
	}
	root, err := res.VCS.Root(ctx, c.Dir)
	end()
	if err != nil {
		return unknown(fmt.Sprintf("the checkout root of `%s` is unread: %v", c.Dir, err))
	}
	// A worktree nested under the workspace's directory is a checkout of its own, with an
	// output store of its own.
	if rel, err := filepath.Rel(realPath(root), realPath(c.Workspace)); err != nil || !filepath.IsLocal(rel) {
		return unknown(fmt.Sprintf("`%s` is in the checkout `%s`, which does not hold the workspace `%s` whose runs this reads; read it from that checkout", c.Dir, root, c.Workspace))
	}
	read := readInput{
		Driver: res.VCS, Root: root, Workspace: c.Workspace, Base: res.Base, Revision: revision,
		Declared: c.Declared,
		Runs: func() ([]cache.Coverage, error) {
			if c.StoreDir == "" {
				return slices.Clone(c.Recorded), nil
			}
			stored, err := cache.ReadCoverage(c.StoreDir)
			return append(stored, c.Recorded...), err
		},
	}
	if c.StoreDir != "" {
		read.Proven = func() ([]verdict, error) { return readProven(c.StoreDir) }
		read.Remember = func(ctx context.Context, p verdict) error { return rememberProof(ctx, c.StoreDir, p) }
		read.Answered = func() ([]answer, error) { return readAnswers(c.StoreDir) }
		read.Keep = func(ctx context.Context, fresh []answer) error { return keepAnswers(ctx, c.StoreDir, fresh) }
	}
	return weigh(ctx, read)
}

// RecordedRuns are the passing runs among captured that ran over a clean tree at a known
// revision. A job row outlives its worker's checkout, so the revision is all that says what a
// run read; a dirty run names none.
func RecordedRuns(captured []jobtypes.CapturedRun) []cache.Coverage {
	var out []cache.Coverage
	for _, c := range captured {
		if !c.Found || c.Failed || c.Dirty || c.Revision == "" || c.Target == "" {
			continue
		}
		out = append(out, cache.Coverage{
			Ref: c.Ref, Project: c.Project, Target: c.Target, Spell: c.Spell,
			TimestampMs: c.TimestampMs, DurationMs: c.DurationMs, Revision: c.Revision, Lease: c.Lease,
			ExtraArgs: slices.Clone(c.ExtraArgs),
		})
	}
	return out
}

func errorMessage(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// Reader answers a read for the checkout holding dir. A guard rule has no workspace on its
// context, so the guard pins one for the rule's member to call.
type Reader func(ctx context.Context, dir, revision string) (types.UnverifiedReport, error)

type readerKey struct{}

// WithReader pins r on ctx.
func WithReader(ctx context.Context, r Reader) context.Context {
	return context.WithValue(ctx, readerKey{}, r)
}

// PinnedReader is the Reader pinned on ctx.
func PinnedReader(ctx context.Context) (Reader, bool) {
	r, ok := ctx.Value(readerKey{}).(Reader)
	return r, ok
}

// evidence matches the checkout's recorded runs to the files a commit changed.
type evidence struct {
	driver types.VCSDriver
	// root is the checkout's top level and workspace the workspace inside it, both with
	// symlinks resolved.
	root, workspace string
	ws              types.TargetPolicyIndex
	runs            []cache.Coverage
	commit          string
	// differing is, per run revision the repository holds, the files it holds unlike
	// commit. ids is commit's content id of each file a run's edits name, "" for a file
	// commit lacks.
	differing map[string]map[string]bool
	ids       map[string]string
	// footprints is each run's, by its index in runs, and declared each magusfile
	// target's. Both name glob sets by index in sets.
	footprints []runFootprint
	declared   []declaredTarget
	sets       GlobSets
	// committed holds each workspace path commit changed and every directory above one. A
	// file commit created may be absent from this tree. Another checkout's run may name it.
	committed map[string]bool
	// groups holds each distinct footprint with its runs. A footprint alone says whether a
	// run read or wrote a file, so active keeps one answer per file. evaluated counts asks.
	groups    []footprintGroup
	active    map[string][]int
	evaluated int

	// recall and keep read and record finished comparisons. Both are nil without a store.
	recall func() ([]answer, error)
	keep   func(context.Context, []answer) error
}

func newEvidence(driver types.VCSDriver, root, workspace string, ws types.TargetPolicyIndex, runs []cache.Coverage, commit string, changed []string) *evidence {
	ev := &evidence{driver: driver, root: root, workspace: workspace, ws: ws, runs: runs, commit: commit, ids: map[string]string{}, committed: map[string]bool{}, active: map[string][]int{}}
	for _, file := range changed {
		rel, inside := WorkspacePath(root, workspace, file)
		for ; inside && rel != "." && !ev.committed[rel]; rel = path.Dir(rel) {
			ev.committed[rel] = true
		}
	}
	ev.index()
	return ev
}

// targetFootprint names the glob sets one target declares as its inputs and its outputs.
// declaresInputs is false for a target whose body names no input: its run reads only the
// paths its command names.
type targetFootprint struct {
	inputs, outputs int
	declaresInputs  bool
	// declaresOutputs marks a generator: a run of it for a file it only reads rewrites its
	// outputs and checks nothing about that file.
	declaresOutputs bool
}

// runFootprint is one run's target footprint and the paths its args name. known is false
// when the run names no target of a project the workspace holds. scoped is set when the
// args name a path, existing or not: such a run read only named.
type runFootprint struct {
	targetFootprint
	known  bool
	scoped bool
	named  []string
}

// declaredTarget is a magusfile target wouldCover may name.
type declaredTarget struct {
	project, target string
	targetFootprint
}

// scope is the paths a run's args name and whether they name any.
type scope struct {
	named  []string
	scoped bool
}

// index roots each target's globs and reads each run's named paths once. Done per changed
// file, it spent a 1104-file push's whole deadline.
func (ev *evidence) index() {
	targets := map[[2]string]targetFootprint{}
	footprint := func(p types.DeclaredProject, target string) targetFootprint {
		key := [2]string{p.Path, target}
		fp, ok := targets[key]
		if !ok {
			// The target's own globs only. The project's sources sit in every cache key,
			// and its outputs in every clean run, so either would let any build verify them.
			t, _ := p.Target(target)
			inputs, outputs := t.Inputs, t.Outputs
			fp = targetFootprint{
				inputs:          ev.sets.Add(inputs),
				outputs:         ev.sets.Add(outputs),
				declaresInputs:  len(inputs) > 0,
				declaresOutputs: len(outputs) > 0,
			}
			targets[key] = fp
		}
		return fp
	}
	scopes := map[[2]string]scope{}
	ev.footprints = make([]runFootprint, len(ev.runs))
	for i, d := range ev.runs {
		p, ok := ev.ws.Project(d.Project)
		if !ok || d.Target == "" {
			continue
		}
		key := [2]string{d.Project, strings.Join(d.ExtraArgs, "\x00")}
		sc, ok := scopes[key]
		if !ok {
			sc = ev.namedPaths(d)
			scopes[key] = sc
		}
		ev.footprints[i] = runFootprint{
			targetFootprint: footprint(p, types.Normalize(bareTarget(d.Target))),
			known:           true, scoped: sc.scoped, named: sc.named,
		}
	}
	for _, p := range ev.ws.Declared {
		for _, target := range p.Magusfile {
			if target != string(types.TargetCI) {
				ev.declared = append(ev.declared, declaredTarget{project: p.Path, target: target, targetFootprint: footprint(p, target)})
			}
		}
	}
	groupIndex := map[string]int{}
	for i, r := range ev.footprints {
		if !r.known {
			continue
		}
		key := fmt.Sprint(r.inputs, r.outputs, r.declaresInputs, r.declaresOutputs, r.scoped, strings.Join(r.named, "\x00"))
		g, seen := groupIndex[key]
		if !seen {
			g = len(ev.groups)
			groupIndex[key] = g
			ev.groups = append(ev.groups, footprintGroup{runFootprint: r})
		}
		ev.groups[g].runs = append(ev.groups[g].runs, i)
	}
}

// footprintGroup is the runs, by index in runs, that share one footprint.
type footprintGroup struct {
	runFootprint
	runs []int
}

// activeGroups is the groups whose runs read or wrote rel, claims being its sets.Claiming.
func (ev *evidence) activeGroups(rel string, claims []bool) []int {
	if got, ok := ev.active[rel]; ok {
		return got
	}
	var got []int
	for g, group := range ev.groups {
		ev.evaluated++
		if group.reads(claims, rel) || group.writes(claims) {
			got = append(got, g)
		}
	}
	ev.active[rel] = got
	return got
}

// covered reports a passing run that read file as commit holds it. A run whose target
// outputs hold file and wrote it covers it too. file is repository-relative.
func (ev *evidence) covered(file string) bool {
	rel, inside := WorkspacePath(ev.root, ev.workspace, file)
	if !inside {
		return false
	}
	for _, g := range ev.activeGroups(rel, ev.sets.Claiming(rel)) {
		for _, i := range ev.groups[g].runs {
			if ev.matches(i, rel, file) {
				return true
			}
		}
	}
	return false
}

// counts reports whether run i passed and read or wrote file as commit holds it.
func (ev *evidence) counts(i int, claims []bool, rel, file string) bool {
	r := ev.footprints[i]
	return (r.reads(claims, rel) || r.writes(claims)) && ev.matches(i, rel, file)
}

// matches is counts for a run that read or wrote file. A path the run's edits name
// compares by content id. Any other compares as its revision holds it.
func (ev *evidence) matches(i int, rel, file string) bool {
	d := ev.runs[i]
	if d.Failed {
		return false
	}
	if d.Dirty {
		if d.Unidentified {
			return false
		}
		if _, unknown := slices.BinarySearch(d.Unknown, rel); unknown {
			return false
		}
		if id, edited := d.Edited[rel]; edited {
			want, asked := ev.ids[file]
			return asked && id == want
		}
	}
	// readRevisions answered every revision the repository holds.
	differing, held := ev.differing[d.Revision]
	return d.Revision != "" && held && !differing[file]
}

// wouldCover names at most three runs that would cover file: targets this store ran over
// it, else magusfile targets whose declared inputs or outputs hold it. A target that
// declares no inputs is never named: which files it reads depends on the paths a command
// passes it, so none of its runs says file is its. Nor is a target that declares outputs
// for a file that is only its input.
func (ev *evidence) wouldCover(file string) []string {
	rel, inside := WorkspacePath(ev.root, ev.workspace, file)
	if !inside {
		return nil
	}
	claims := ev.sets.Claiming(rel)
	var out []string
	add := func(command string) {
		if len(out) < maxCommands && !slices.Contains(out, command) {
			out = append(out, command)
		}
	}
	for i, d := range ev.runs {
		if len(out) == maxCommands {
			return out
		}
		r := ev.footprints[i]
		target := bareTarget(d.Target)
		switch {
		case r.writes(claims):
			add(hint.Run.With(target, d.Project))
		case !r.known || !r.declaresInputs || !claims[r.inputs] || r.declaresOutputs:
		case r.scoped:
			add(hint.Run.With(target, d.Project, "--", projectRelative(d.Project, rel)))
		default:
			add(hint.Run.With(target, d.Project))
		}
	}
	for _, t := range ev.declared {
		if claims[t.outputs] || claims[t.inputs] && !t.declaresOutputs {
			add(hint.Run.With(t.target, t.project))
		}
	}
	return out
}

// declares reports whether a target of the workspace declares file among its inputs or
// outputs.
func (ev *evidence) declares(file string) bool {
	rel, inside := WorkspacePath(ev.root, ev.workspace, file)
	if !inside {
		return false
	}
	claims := ev.sets.Claiming(rel)
	return slices.ContainsFunc(ev.declared, func(t declaredTarget) bool { return claims[t.inputs] || claims[t.outputs] }) ||
		slices.ContainsFunc(ev.groups, func(g footprintGroup) bool { return claims[g.inputs] || claims[g.outputs] })
}

// claimingRuns lists the runs whose target claims a file of unverified, with the files of
// changed each claims and reads.
func (ev *evidence) claimingRuns(changed []string, unverified []types.UnverifiedFile) []types.RunEvidence {
	claimed := make([]bool, len(ev.groups))
	for _, f := range unverified {
		rel, inside := WorkspacePath(ev.root, ev.workspace, f.Path)
		if !inside {
			continue
		}
		claims := ev.sets.Claiming(rel)
		for g, group := range ev.groups {
			claimed[g] = claimed[g] || group.claimsFile(claims, rel)
		}
	}
	var relevant []int
	for g, group := range ev.groups {
		if claimed[g] {
			relevant = append(relevant, group.runs...)
		}
	}
	if len(relevant) == 0 {
		return nil
	}
	slices.Sort(relevant)
	out := make([]types.RunEvidence, len(relevant))
	at := make(map[int]int, len(relevant))
	for pos, i := range relevant {
		d := ev.runs[i]
		at[i] = pos
		out[pos] = types.RunEvidence{
			Ref: d.Ref, Project: d.Project, Target: bareTarget(d.Target), Revision: d.Revision,
			Dirty: d.Dirty, Failed: d.Failed, Cached: d.Cached,
		}
	}
	for _, file := range changed {
		rel, inside := WorkspacePath(ev.root, ev.workspace, file)
		if !inside {
			continue
		}
		claims := ev.sets.Claiming(rel)
		for g, group := range ev.groups {
			if !claimed[g] || !group.claimsFile(claims, rel) {
				continue
			}
			for _, i := range group.runs {
				run := &out[at[i]]
				run.Claims = append(run.Claims, file)
				if ev.counts(i, claims, rel, file) {
					run.Reads = append(run.Reads, file)
				}
			}
		}
	}
	return out
}

// claimsFile reports whether the run's target declares rel among its inputs or outputs, or,
// for a target that declares no inputs, whether the run's command named it. claims is
// sets.Claiming(rel).
func (r runFootprint) claimsFile(claims []bool, rel string) bool {
	return r.known && (claims[r.inputs] || claims[r.outputs] || !r.declaresInputs && r.names(rel, false))
}

// reads reports whether the run read rel: its target declares rel among its inputs and the
// run named no path or one holding rel, or its target declares no inputs and the run named
// a path holding rel. claims is sets.Claiming(rel).
func (r runFootprint) reads(claims []bool, rel string) bool {
	switch {
	case !r.known:
		return false
	case !r.declaresInputs:
		return r.names(rel, false)
	}
	return claims[r.inputs] && (!r.scoped || r.names(rel, true))
}

// names reports whether the run's args name rel or a directory holding it. whole lets a
// named `.` hold every file: true only for a target whose declared inputs already bound
// what it read, since `-- .` on a target that declares none would otherwise verify the
// whole workspace with a run that may have done nothing.
func (r runFootprint) names(rel string, whole bool) bool {
	return slices.ContainsFunc(r.named, func(n string) bool {
		return n == "." && whole || n == rel || n != "." && strings.HasPrefix(rel, n+"/")
	})
}

// namedPaths are the workspace paths run d's forwarded args name, read against its
// project and then the workspace, spelled exactly as the tree spells them: on a disk that
// ignores case, `-run Docs` names no `docs/`. A trailing `/...` is dropped, so `./pkg/...`
// names pkg and every directory under it. The word after an option is its value, never a
// named path: `-o ./out` names nothing, and neither does `-v ./pkg`, which reads the same.
// A word shaped as a path (holding a slash or starting with a dot) scopes the run even when
// it names nothing, so a typo or a skipped value does not widen the run to every file.
// `-run Push` names no path and scopes nothing.
func (ev *evidence) namedPaths(d cache.Coverage) scope {
	var sc scope
	value, positional := false, false
	for _, arg := range d.ExtraArgs {
		switch {
		case arg == "--" && !positional:
			positional, value = true, false
			continue
		case !positional && strings.HasPrefix(arg, "-") && arg != "-":
			_, _, joined := strings.Cut(arg, "=")
			value = !joined
			continue
		case arg == "":
			value = false
			continue
		}
		pathShaped := strings.Contains(arg, "/") || strings.HasPrefix(arg, ".")
		sc.scoped = sc.scoped || pathShaped
		if value {
			value = false
			continue
		}
		arg = strings.TrimSuffix(arg, "/...")
		for _, c := range []string{path.Join(d.Project, arg), path.Clean(arg)} {
			if filepath.IsLocal(filepath.FromSlash(c)) && (ev.committed[c] || spelledAsIs(ev.workspace, c)) {
				sc.named = append(sc.named, c)
				sc.scoped = true
				break
			}
		}
	}
	return sc
}

// spelledAsIs reports whether rel, slash-separated, names an entry under root with every
// element spelled as the directory lists it.
func spelledAsIs(root, rel string) bool {
	if rel == "." {
		return true
	}
	dir := root
	for _, name := range strings.Split(rel, "/") {
		entries, err := os.ReadDir(dir)
		if err != nil || !slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() == name }) {
			return false
		}
		dir = filepath.Join(dir, name)
	}
	return true
}

// writes reports whether the run's target declares, among its outputs, the file claims is
// sets.Claiming of.
func (r runFootprint) writes(claims []bool) bool {
	return r.known && claims[r.outputs]
}

// readRevisions answers what matches compares: the files each run's revision holds unlike
// commit, and commit's content id of each file a run's edits name.
func (ev *evidence) readRevisions(ctx context.Context, files []string) error {
	compared := map[string][]string{}
	asked := map[[2]string]bool{}
	var edited []string
	for _, file := range files {
		rel, inside := WorkspacePath(ev.root, ev.workspace, file)
		if !inside {
			continue
		}
		claims := ev.sets.Claiming(rel)
		named := false
		for _, g := range ev.activeGroups(rel, claims) {
			for _, i := range ev.groups[g].runs {
				d := ev.runs[i]
				if d.Failed {
					continue
				}
				if _, in := d.Edited[rel]; d.Dirty && in {
					named = true
					continue
				}
				if d.Revision == "" {
					continue
				}
				if key := [2]string{d.Revision, file}; !asked[key] {
					asked[key] = true
					compared[d.Revision] = append(compared[d.Revision], file)
				}
			}
		}
		if named {
			edited = append(edited, file)
		}
	}
	end := jobs.TimeCall(ctx, callRevisions)
	err := ev.compareRevisions(ctx, compared, files)
	end()
	if err != nil {
		return err
	}
	return ev.readContentIDs(ctx, edited)
}

// readContentIDs names commit's content id of each of files. It reads no body: a driver
// that names no ids leaves every file unasked, and no edit then counts.
func (ev *evidence) readContentIDs(ctx context.Context, files []string) error {
	identifier, ok := ev.driver.(vcs.ContentIdentifier)
	if len(files) == 0 || !ok {
		return nil
	}
	defer jobs.TimeCall(ctx, callIDs)()
	ids, err := identifier.ContentIDsAt(ctx, ev.root, ev.commit, files)
	if err != nil {
		return err
	}
	for _, file := range files {
		ev.ids[file] = ids[file]
	}
	return nil
}

// bareTarget strips the charms a stored run's target carries (`lint:rw`).
func bareTarget(stored string) string {
	name, _, _ := strings.Cut(stored, ":")
	return name
}

// projectRelative is rel, workspace-relative, as project's args read it.
func projectRelative(project, rel string) string {
	if project == "." {
		return rel
	}
	return strings.TrimPrefix(rel, project+"/")
}

// realPath resolves symlinks through the nearest existing ancestor, so a directory that is
// gone still compares equal to its registration.
func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	parent := filepath.Dir(p)
	if parent == p {
		return p
	}
	return filepath.Join(realPath(parent), filepath.Base(p))
}
