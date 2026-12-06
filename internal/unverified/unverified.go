package unverified

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/internal/cache"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/job"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

// maxCommands is how many `magus run` lines a file names.
const maxCommands = 3

// The steps of a read, as a [job.CallClock] on ctx times them.
const (
	callResolve   = "unverified.resolve"
	callRange     = "unverified.range"
	callOpen      = "unverified.open"
	callRuns      = "unverified.runs"
	callIndex     = "unverified.index"
	callRevisions = "unverified.revisions"
	callBodies    = "unverified.bodies"
)

// readInput is one read: a checkout and the revision to weigh in it.
type readInput struct {
	Driver types.VCSDriver
	// Root is the checkout's top level and Workspace the workspace root inside it.
	Root, Workspace string
	// Base is the ref the merge base is taken with, Revision the full id read.
	Base, Revision string
	// Projects opens the workspace, whose targets' declared inputs and outputs say what a
	// run read. Runs lists the descriptors of the checkout's output store. Both are
	// called once, in the order the report's unknown names them.
	Projects func(context.Context) (Projects, error)
	Runs     func() ([]cache.OutputDescriptor, error)
	// KeyInputs are the lines the store keeps for one cache key. Their src lines hold the
	// content each source had when a run keyed on it.
	KeyInputs func(key string) ([]string, error)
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
	end := job.TimeCall(ctx, callRange)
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
	step = "the workspace did not open, so no target's inputs are known"
	end = job.TimeCall(ctx, callOpen)
	ws, err := in.Projects(ctx)
	end()
	if err != nil || ctx.Err() != nil {
		return unknown(step, cmp.Or(err, ctx.Err()))
	}
	step = "the output store is unread"
	end = job.TimeCall(ctx, callRuns)
	runs, err := in.Runs()
	end()
	if err != nil || ctx.Err() != nil {
		return unknown(step, cmp.Or(err, ctx.Err()))
	}
	slices.SortStableFunc(runs, func(a, b cache.OutputDescriptor) int {
		return cmp.Or(cmp.Compare(b.TimestampMs, a.TimestampMs), cmp.Compare(b.PersistedNs, a.PersistedNs))
	})
	end = job.TimeCall(ctx, callIndex)
	ev := newEvidence(in.Driver, realPath(in.Root), realPath(in.Workspace), ws, runs, in.Revision, in.KeyInputs)
	end()
	step = fmt.Sprintf("comparing the runs' revisions with `%s`", short)
	if err := ev.readRevisions(ctx, changed); err != nil || ctx.Err() != nil {
		return unknown(step, cmp.Or(err, ctx.Err()))
	}
	for _, file := range changed {
		if !ev.covered(file) {
			report.Unverified = append(report.Unverified, types.UnverifiedFile{Path: file, Declared: ev.declares(file), Commands: ev.wouldCover(file)})
		}
	}
	report.Runs = ev.claimingRuns(changed, report.Unverified)
	return report
}

// Checkout is where a read happens: the checkout holding Dir, its workspace and the output
// store recorded there.
type Checkout struct {
	// Dir is any directory of the checkout, Workspace the workspace root and CacheDir the
	// store's directory. CacheDir is empty for a checkout no workspace holds, which has
	// recorded no run.
	Dir, Workspace, CacheDir string
	VCS                      types.VCSOptions
	// Recorded are runs kept outside the store, from [RecordedRuns]. They weigh as the
	// store's runs do.
	Recorded []cache.OutputDescriptor
	// Projects opens the workspace, as readInput.Projects.
	Projects func(context.Context) (Projects, error)
}

// Projects is what a read asks of a workspace: every project, and one by its path.
type Projects interface {
	All() []*types.Project
	Get(path string) *types.Project
}

// NoProjects are the projects of a checkout no magus workspace holds. A read over them
// declares no target, so every changed file is one no target reads.
var NoProjects Projects = noProjects{}

type noProjects struct{}

func (noProjects) All() []*types.Project     { return nil }
func (noProjects) Get(string) *types.Project { return nil }

// Open resolves c's version control and its top level, then reads revision there.
//
// A passing attempt covers a path only if its scoped inputs include the path and its bytes
// match the commit. A run over uncommitted edits is matched by the content its cache key
// recorded. A cache hit records a new attempt. Attempt history is checkout-local.
func Open(ctx context.Context, c Checkout, revision string) types.UnverifiedReport {
	unknown := func(why string) types.UnverifiedReport {
		return types.UnverifiedReport{Revision: revision, Unknown: why}
	}
	end := job.TimeCall(ctx, callResolve)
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
	return weigh(ctx, readInput{
		Driver: res.VCS, Root: root, Workspace: c.Workspace, Base: res.Base, Revision: revision,
		Projects: c.Projects,
		Runs: func() ([]cache.OutputDescriptor, error) {
			if c.CacheDir == "" {
				return []cache.OutputDescriptor{}, nil
			}
			stored, err := cache.NewOutputStore(c.CacheDir).ListDescriptors()
			return append(stored, c.Recorded...), err
		},
		KeyInputs: func(key string) ([]string, error) {
			if c.CacheDir == "" {
				return nil, fs.ErrNotExist
			}
			return cache.NewOutputStore(c.CacheDir).KeyInputsByKey(key)
		},
	})
}

// RecordedRuns are the passing runs among captured that ran over a clean tree at a known
// revision. A job row outlives its worker's checkout, so the revision is all that says what a
// run read; a dirty run names none.
func RecordedRuns(captured []jobtypes.CapturedRun) []cache.OutputDescriptor {
	var out []cache.OutputDescriptor
	for _, c := range captured {
		if !c.Found || c.Failed || c.Dirty || c.Revision == "" || c.Target == "" {
			continue
		}
		out = append(out, cache.OutputDescriptor{
			Ref: c.Ref, Project: c.Project, Target: c.Target, Spell: c.Spell, Attempt: c.AttemptID,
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
	ws              Projects
	runs            []cache.OutputDescriptor
	commit          string
	// differing is, per clean run's revision the repository holds, the files it holds
	// unlike commit. committed is commit's copy of each file a run with uncommitted edits
	// read, absent for a file commit lacks.
	differing map[string]map[string]bool
	committed map[string]committedFile
	// keyInputs reads a cache key's stored lines. sources is, per key read, the content
	// hash its src lines hold for each workspace path.
	keyInputs func(key string) ([]string, error)
	sources   map[string]map[string]string
	// footprints is each run's, by its index in runs, and declared each magusfile
	// target's. Both name glob sets by index in sets.
	footprints []runFootprint
	declared   []declaredTarget
	sets       GlobSets
}

// committedFile is one file as commit holds it. sum is its content hash, spelled as a cache
// key's src line spells one.
type committedFile struct {
	body, sum string
	present   bool
}

func newCommittedFile(body string) committedFile {
	sum := sha256.Sum256([]byte(body))
	return committedFile{body: body, sum: hex.EncodeToString(sum[:]), present: true}
}

func newEvidence(driver types.VCSDriver, root, workspace string, ws Projects, runs []cache.OutputDescriptor, commit string, keyInputs func(string) ([]string, error)) *evidence {
	ev := &evidence{
		driver: driver, root: root, workspace: workspace, ws: ws, runs: runs, commit: commit,
		committed: map[string]committedFile{}, keyInputs: keyInputs, sources: map[string]map[string]string{},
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
	footprint := func(p *types.Project, target string) targetFootprint {
		key := [2]string{p.Path, target}
		fp, ok := targets[key]
		if !ok {
			inputs, outputs := rootedInputs(p, target), rootedOutputs(p, target)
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
		p := ev.ws.Get(d.Project)
		if p == nil || d.Target == "" {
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
	for _, p := range ev.ws.All() {
		for _, target := range p.MagusfileTargets {
			if target != string(types.TargetCI) {
				ev.declared = append(ev.declared, declaredTarget{project: p.Path, target: target, targetFootprint: footprint(p, target)})
			}
		}
	}
}

// clean reports a run whose tree held no uncommitted edit at a known revision: its revision
// alone says what each file held when it ran.
func clean(d cache.OutputDescriptor) bool {
	return d.Revision != "" && !d.Dirty
}

// covered reports a passing run that read file as commit holds it. A run whose target
// outputs hold file and wrote it covers it too. file is repository-relative.
func (ev *evidence) covered(file string) bool {
	rel, inside := WorkspacePath(ev.root, ev.workspace, file)
	if !inside {
		return false
	}
	claims := ev.sets.Claiming(rel)
	for i := range ev.runs {
		if ev.counts(i, claims, rel, file) {
			return true
		}
	}
	return false
}

// counts reports whether run i passed and read or wrote file as commit holds it.
func (ev *evidence) counts(i int, claims []bool, rel, file string) bool {
	d := ev.runs[i]
	if d.Failed {
		return false
	}
	read, wrote := ev.reads(i, claims, rel), ev.writes(i, claims)
	if !read && !wrote {
		return false
	}
	if clean(d) {
		// readRevisions answered every revision the repository holds.
		differing, held := ev.differing[d.Revision]
		return held && !differing[file]
	}
	// A run that wrote file may have rewritten what its key recorded.
	if read && !wrote {
		if same, recorded := ev.recordedAsCommitted(d, rel, file); recorded {
			return same
		}
	}
	return ev.unchangedSince(d, file, wrote && !read)
}

// recordedAsCommitted reports whether run d's cache key recorded the content of rel, and
// whether that content is commit's copy of file. When it recorded none, the tree's dates
// are asked instead.
func (ev *evidence) recordedAsCommitted(d cache.OutputDescriptor, rel, file string) (same, recorded bool) {
	want, asked := ev.committed[file]
	if !asked || d.Key == "" {
		return false, false
	}
	sources, read := ev.sources[d.Key]
	if !read {
		sources = map[string]string{}
		// An unreadable file reads as a key with no lines, as a pruned store leaves it.
		lines, _ := ev.keyInputs(d.Key)
		for _, line := range lines {
			if path, sum, ok := keyedSource(line); ok {
				sources[path] = sum
			}
		}
		ev.sources[d.Key] = sources
	}
	sum, held := sources[rel]
	if !held {
		return false, false
	}
	return want.present && sum == want.sum, true
}

// keyedSource is the path and content hash of a cache key's "src:<path>:<hash>:<x>" line,
// read from the right since a path may hold a colon. internal/cache keeps its parser
// unexported, and the root package's copy returns only the path.
func keyedSource(line string) (path, sum string, ok bool) {
	rest, ok := strings.CutPrefix(line, "src:")
	if !ok {
		return "", "", false
	}
	i := strings.LastIndexByte(rest, ':')
	if i < 0 {
		return "", "", false
	}
	j := strings.LastIndexByte(rest[:i], ':')
	if j <= 0 {
		return "", "", false
	}
	return rest[:j], rest[j+1 : i], true
}

// unchangedSince reports whether the tree holds file as commit does and has not written it
// since run d started, or, for a run that only wrote it, since d finished: then the file
// was, when d read it, what commit holds. A deletion dates only its directory.
func (ev *evidence) unchangedSince(d cache.OutputDescriptor, file string, wrote bool) bool {
	want, asked := ev.committed[file]
	if !asked {
		return false
	}
	started := time.UnixMilli(d.TimestampMs - d.DurationMs)
	if wrote {
		started = time.UnixMilli(d.TimestampMs)
	}
	full := filepath.Join(ev.root, filepath.FromSlash(file))
	info, err := os.Lstat(full)
	if errors.Is(err, fs.ErrNotExist) {
		dir, err := os.Lstat(filepath.Dir(full))
		return !want.present && err == nil && !dir.ModTime().After(started)
	}
	if err != nil || !want.present || info.ModTime().After(started) {
		return false
	}
	body, err := os.ReadFile(full)
	return err == nil && string(body) == want.body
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
		case ev.writes(i, claims):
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
		slices.ContainsFunc(ev.footprints, func(r runFootprint) bool { return r.known && (claims[r.inputs] || claims[r.outputs]) })
}

// claimingRuns lists the runs whose target claims a file of unverified, with the files of
// changed each claims and reads.
func (ev *evidence) claimingRuns(changed []string, unverified []types.UnverifiedFile) []types.RunEvidence {
	var relevant []int
	for i := range ev.runs {
		if !ev.footprints[i].known {
			continue
		}
		for _, f := range unverified {
			if rel, inside := WorkspacePath(ev.root, ev.workspace, f.Path); inside && ev.claimsFile(i, ev.sets.Claiming(rel), rel) {
				relevant = append(relevant, i)
				break
			}
		}
	}
	if len(relevant) == 0 {
		return nil
	}
	out := make([]types.RunEvidence, 0, len(relevant))
	for _, i := range relevant {
		d := ev.runs[i]
		run := types.RunEvidence{
			Ref: d.Ref, Project: d.Project, Target: bareTarget(d.Target), Revision: d.Revision,
			Dirty: d.Dirty, Failed: d.Failed, Cached: d.Cached,
		}
		for _, file := range changed {
			rel, inside := WorkspacePath(ev.root, ev.workspace, file)
			if !inside {
				continue
			}
			claims := ev.sets.Claiming(rel)
			if !ev.claimsFile(i, claims, rel) {
				continue
			}
			run.Claims = append(run.Claims, file)
			if ev.counts(i, claims, rel, file) {
				run.Reads = append(run.Reads, file)
			}
		}
		out = append(out, run)
	}
	return out
}

// claimsFile reports whether run i's target declares rel among its inputs or outputs, or,
// for a target that declares no inputs, whether the run's command named it. claims is
// sets.Claiming(rel).
func (ev *evidence) claimsFile(i int, claims []bool, rel string) bool {
	r := ev.footprints[i]
	return r.known && (claims[r.inputs] || claims[r.outputs] || !r.declaresInputs && r.names(rel, false))
}

// reads reports whether run i read rel: its target declares rel among its inputs and the
// run named no path or one holding rel, or its target declares no inputs and the run named
// a path holding rel. claims is sets.Claiming(rel).
func (ev *evidence) reads(i int, claims []bool, rel string) bool {
	r := ev.footprints[i]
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
func (ev *evidence) namedPaths(d cache.OutputDescriptor) scope {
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
			if filepath.IsLocal(filepath.FromSlash(c)) && spelledAsIs(ev.workspace, c) {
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

// writes reports whether run i's target declares, among its outputs, the file claims is
// sets.Claiming of.
func (ev *evidence) writes(i int, claims []bool) bool {
	r := ev.footprints[i]
	return r.known && claims[r.outputs]
}

// readRevisions answers what counts compares: which files each clean run's revision holds
// unlike commit, and commit's copy of each file a run with uncommitted edits read. A
// process per file and revision spent a 1104-file push's deadline.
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
		read := false
		for i, d := range ev.runs {
			if d.Failed || !ev.reads(i, claims, rel) && !ev.writes(i, claims) {
				continue
			}
			if !clean(d) {
				read = true
				continue
			}
			if key := [2]string{d.Revision, file}; !asked[key] {
				asked[key] = true
				compared[d.Revision] = append(compared[d.Revision], file)
			}
		}
		if read {
			edited = append(edited, file)
		}
	}
	end := job.TimeCall(ctx, callRevisions)
	differing, err := vcs.DifferingPathsByRevision(ctx, ev.driver, ev.root, ev.commit, compared)
	end()
	if err != nil {
		return err
	}
	ev.differing = make(map[string]map[string]bool, len(differing))
	for rev, paths := range differing {
		ev.differing[rev] = make(map[string]bool, len(paths))
		for _, p := range paths {
			ev.differing[rev][p] = true
		}
	}
	return ev.readCommitFiles(ctx, edited)
}

// readCommitFiles reads commit's copy of each of files, through one batch where the driver
// opens one.
func (ev *evidence) readCommitFiles(ctx context.Context, files []string) error {
	if len(files) == 0 {
		return nil
	}
	defer job.TimeCall(ctx, callBodies)()
	opener, ok := ev.driver.(vcs.ObjectBatchOpener)
	if !ok {
		for _, file := range files {
			body, err := ev.driver.ReadFileAt(ctx, ev.root, ev.commit, file)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// ReadFileAt errs on a path the revision lacks.
			if err != nil {
				ev.committed[file] = committedFile{}
				continue
			}
			ev.committed[file] = newCommittedFile(body)
		}
		return nil
	}
	batch, err := opener.OpenObjectBatch(ctx, ev.root, ev.commit)
	if err != nil {
		return err
	}
	for _, file := range files {
		// A batch request is one line.
		if strings.ContainsAny(file, "\n\r") {
			continue
		}
		body, err := batch.Read(file)
		switch {
		case errors.Is(err, vcs.ErrObjectMissing):
			ev.committed[file] = committedFile{}
		case err != nil:
			return errors.Join(fmt.Errorf("read %s at %s: %w", file, ev.commit, err), batch.Close())
		default:
			ev.committed[file] = newCommittedFile(body)
		}
	}
	return batch.Close()
}

// rootedInputs is the inputs target's body declares in p, rooted at the workspace, none
// for a target that declares none. internal/guard's copy falls back to the project's
// sources, which every target's cache key holds; read as what a run read, that fallback
// let a clean build verify every file of the project.
func rootedInputs(p *types.Project, target string) []types.Glob {
	refs := p.TargetInputs[target]
	out := make([]types.Glob, len(refs))
	for i, r := range refs {
		out[i] = r.Rooted(p.Path)
	}
	return out
}

// rootedOutputs is target's own declared outputs in p, rooted at the workspace. Project
// outputs do not count: any clean run would then cover them.
func rootedOutputs(p *types.Project, target string) []types.Glob {
	refs := p.TargetOutputs[target]
	out := make([]types.Glob, len(refs))
	for i, r := range refs {
		out[i] = r.Rooted(p.Path)
	}
	return out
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
