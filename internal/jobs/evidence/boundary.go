package evidence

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

	"github.com/egladman/magus"
	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/internal/jobs"
	"github.com/egladman/magus/internal/log/attr"
	jobtypes "github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

// DeletionCandidates is the unreferenced symbols in row's write paths that their own file
// does not name, and how many it left out. No symbol index answers nil: that is not the same
// as nothing to delete, and the fork must not fail for it.
func DeletionCandidates(ctx context.Context, load func(context.Context) *knowledge.Graph, row jobtypes.Job) (candidates []types.UnreferencedEntry, leftOut int) {
	if row.ReadOnly || len(row.Paths.Write) == 0 {
		return nil, 0
	}
	g := load(ctx)
	if g == nil {
		return nil, 0
	}
	for _, e := range jobs.UnreferencedInPaths(row, g.Unreferenced()) {
		if g.UsedInOwnFile(e.ID) {
			leftOut++
			continue
		}
		candidates = append(candidates, e)
	}
	return candidates, leftOut
}

// ReferencedOutside is the files outside row's write paths that use what they define, and
// the gap that makes the list unknown. With no graph, or one holding no symbols, Referrers
// answers nil for every file, which reads the same as nothing outside using them.
func ReferencedOutside(ctx context.Context, load func(context.Context) *knowledge.Graph, root string, row jobtypes.Job, projects []*types.Project) (files []jobs.ReferencedFile, gap string) {
	if row.ReadOnly || len(row.Paths.Write) == 0 {
		return nil, ""
	}
	g := load(ctx)
	if g == nil || !g.HasSymbols() {
		return nil, jobs.NoSymbolIndex()
	}
	return jobs.ReferencedOutside(root, row, projects, g.Referrers), ""
}

// leaseAffinityCommits is how far back the co-change scan reads. Wide enough that a
// coupling has to be a habit rather than one refactor, narrow enough that a boundary
// two owners ago does not warn about a partition nobody runs any more.
const leaseAffinityCommits = 200

// LeaseBoundary derives what the WORKSPACE says about one lease: the projects its write
// paths reach, the paths its own declarations put out of reach, and the projects that
// change alongside the leased ones.
//
// This is the half a hand-written ledger row cannot carry. An orchestrator writes down
// the deny paths it REMEMBERED; the generated outputs of every project a lease
// invalidates, and the paths a sibling lease is holding right now, hold whether anybody
// remembered them or not.
//
// A read-only lease has no write set, so it gets none of this: the skill puts such a row
// outside the collision analysis entirely.
//
// A workspace that will not load DEGRADES rather than failing, the way the graph evidence
// already does: the row alone carries the criteria, the boundary and the check, and a worker
// in a tree whose magusfile is mid-edit is exactly who needs to read them.
func LeaseBoundary(ctx context.Context, root string, store *jobs.Store, row jobtypes.Job, leases []jobtypes.Job, graph *Graph, env Env) jobs.TermsFacts {
	if len(row.Paths.Write) == 0 {
		return jobs.TermsFacts{}
	}
	m, err := env.LoadMagus(ctx, root)
	if err != nil {
		return jobs.TermsFacts{WorkspaceCold: true}
	}
	affected, err := m.AffectedFromPaths(ctx, row.Paths.Write)
	if err != nil {
		return jobs.TermsFacts{WorkspaceCold: true}
	}
	derived := generatedBoundary(m, affected.Affected, row.Paths.Write)
	here := jobs.WorkingCheckout(cmp.Or(row.CheckoutRoot, m.Root()), row)
	quiet := quietWindow{now: time.Now().Unix()}
	if quiet.after, err = store.StaleAfter(); err != nil {
		slog.WarnContext(ctx, "no lease holder was checked for quiet (MGS3059)", attr.Error(err), attr.Notice("warn"))
	}
	derived = append(derived, leasedBoundary(row, leases, here, func() ([]*types.Project, string) { return m.All(), "" }, quiet)...)
	derived = append(derived, sharedBoundary(m, affected.Seed)...)
	regenerated, unrun := env.Notes(ctx, m, row)
	deletions, deletionsLeftOut := DeletionCandidates(ctx, graph.LoadScoped(row.Paths.Write), row)
	facts := jobs.TermsFacts{
		Projects:           affected.Affected,
		DerivedDenyPaths:   derived,
		RegeneratedOutside: regenerated,
		UnrunGates:         unrun,
		Affinity:           leaseAffinity(ctx, m, affected.Seed),
		Stage:              types.NewestReleaseStage(rootTags(ctx, m)),
		DeletionCandidates: deletions,
		DeletionsLeftOut:   deletionsLeftOut,
		TestScope:          jobs.NarrowTestScope(m.All(), row.Paths.Write, here),
	}
	facts.ReferencedOutside, facts.ReferencedOutsideGap = ReferencedOutside(ctx, graph.LoadScoped(row.Paths.Write), m.Root(), row, m.All())
	// A history file that does not read leaves the section out, the way Affinity's scan does.
	if grouping, err := store.GroupingLens(ctx, affected.Seed); err == nil {
		facts.Grouping = &grouping
	}
	return facts
}

// generatedBoundary is the declared output globs, across every project the lease
// invalidates, that land INSIDE its write paths.
//
// The intersection is what makes this a boundary rather than an inventory. This
// workspace declares around a hundred output globs; listing them all buries the two or
// three a given worker could actually hand-edit, and the worker is already fenced out of
// everything beyond its write paths. What it cannot know without being told is that a
// file it legitimately owns the directory of is generated.
//
// The AFFECTED set rather than the seeds, because a project writes outputs into trees it
// does not own: a glob from a downstream project can land in this lease's paths.
func generatedBoundary(m *magus.Magus, projects, owned []string) []jobs.TermsBoundary {
	var out []jobs.TermsBoundary
	seen := map[string]bool{}
	for _, path := range projects {
		p := m.Get(path)
		if p == nil {
			continue
		}
		for _, glob := range p.AllOutputs() {
			rooted := glob.Root(p.Path)
			if seen[rooted.String()] || !slices.ContainsFunc(owned, func(o string) bool { return jobtypes.PathsIntersect(o, rooted.Pattern) }) {
				continue
			}
			seen[rooted.String()] = true
			reason := fmt.Sprintf("generated by %s: regenerate it, never hand-edit", types.ProjectLabel(p.Path, p.Name))
			if len(rooted.Except) > 0 {
				// The carved-out files are hand-maintained, and a worker must not read
				// the pattern as a fence around them.
				reason = fmt.Sprintf("generated by %s, except %s: regenerate it, never hand-edit",
					types.ProjectLabel(p.Path, p.Name), strings.Join(rooted.Except, ", "))
			}
			out = append(out, jobs.TermsBoundary{Path: rooted.Pattern, Reason: reason})
		}
	}
	return out
}

// leasedBoundary is every path another [job.Editing] lease owns ([jobtypes.Job.HardPaths]). A
// terminal or exited row claims nothing: that is the same rule the overlap report follows,
// and the reason a worker releasing a path early lets a waiter start against it.
//
// An ANCESTOR claims nothing against its descendant either: a child is forked inside its
// parent's boundary, so listing the parent's paths would put the child's own out of reach.
//
// Nor does a lease in another checkout claim a generated output ([job.HeldApart]): row's
// holder, working in here, regenerates its own copy.
func leasedBoundary(row jobtypes.Job, leases []jobtypes.Job, here string, projects jobs.Projects, quiet quietWindow) []jobs.TermsBoundary {
	ancestors := jobtypes.Ancestors(leases, row.ID)
	var out []jobs.TermsBoundary
	for _, other := range leases {
		if _, blocked := jobtypes.BlockedOn(leases, other); other.ID == row.ID || !jobs.Editing(other) || blocked ||
			slices.ContainsFunc(ancestors, func(a jobtypes.Job) bool { return a.ID == other.ID }) {
			continue
		}
		for _, p := range other.HardPaths() {
			if apart, _ := jobs.HeldApart(here, other, projects, p); apart {
				continue
			}
			out = append(out, jobs.TermsBoundary{Path: p, Reason: quiet.reason(leases, other, p)})
		}
	}
	return out
}

// quietWindow is jobs.stale_after as of now, in unix seconds. A holder quiet past it keeps
// its paths, since quiet is not proof it left; its reason becomes MGS3059. A zero after
// flags no holder.
type quietWindow struct {
	now   int64
	after time.Duration
}

func (q quietWindow) reason(leases []jobtypes.Job, other jobtypes.Job, path string) string {
	if !jobtypes.StaleAt(leases, other, q.now, q.after) {
		return fmt.Sprintf("owned by live lease %s: coordinate, never work around", other.ID)
	}
	since, _ := jobtypes.IdleSince(leases, other)
	idle := time.Duration(q.now-since) * time.Second
	return types.FormatDiagnostic(types.LeaseHolderQuiet, fmt.Sprintf(
		"%s is held by job %s, untouched for %s (jobs.stale_after is %s); the root or a person checks it: `%s job prune --dry-run --all %s`",
		path, other.ID, minutes(idle), minutes(q.after), hint.BinaryName(), other.ID))
}

// minutes renders d to the minute without its zero units: 5h12m, 1h, 45m.
func minutes(d time.Duration) string {
	if d < time.Minute {
		return d.Round(time.Second).String()
	}
	s := strings.TrimSuffix(d.Round(time.Minute).String(), "0s")
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// rootTags is every tag of m's root, none when its VCS will not list them, which leaves
// the release stage unknown.
func rootTags(ctx context.Context, m *magus.Magus) []types.VCSTag {
	res, err := vcs.Resolve(ctx, m.Root(), "", m.VCSOptions())
	if err != nil || res.VCS == nil {
		return nil
	}
	tags, err := res.VCS.Tags(ctx, m.Root(), "")
	if err != nil {
		return nil
	}
	return tags
}

// sharedBoundary is the files in the workspace root and the lease's own project
// directories that decide what every tool DOES: dependency locks, rule sets, toolchain
// pins, the workspace config, and the files magus maintains itself.
//
// One owner each, which is the skill's collision rule. They are named from what is on
// disk rather than from a list of every manifest a monorepo could hold, so the boundary
// describes this workspace instead of a catalogue.
func sharedBoundary(m *magus.Magus, seeds []string) []jobs.TermsBoundary {
	var out []jobs.TermsBoundary
	seen := map[string]bool{}
	for _, dir := range append([]string{"."}, seeds...) {
		entries, err := os.ReadDir(filepath.Join(m.Root(), filepath.FromSlash(dir)))
		if err != nil {
			continue
		}
		for _, e := range entries {
			rel := path.Join(dir, e.Name())
			if e.IsDir() || seen[rel] {
				continue
			}
			reason := sharedReason(rel, e.Name())
			if reason == "" {
				continue
			}
			seen[rel] = true
			out = append(out, jobs.TermsBoundary{Path: rel, Reason: reason})
		}
	}
	return out
}

// sharedReason says why a file has one owner, or "" for one that does not.
func sharedReason(rel, name string) string {
	switch {
	case name == config.Filename:
		return "workspace configuration: changing it changes the plan every lease is running"
	case types.IsMagusMaintained(rel):
		return "magus maintains this file itself"
	case types.LooksLikeBuildInput(rel):
		return "shared build input: it decides what the tools do, so it has one owner"
	default:
		return ""
	}
}

// leaseAffinity reports the undeclared couplings between a leased project and one outside
// the lease, loudest first.
//
// A pair INSIDE the lease is dropped: two projects one worker owns move together by
// assignment, and saying so is not evidence about anything. A pair that declares its
// dependency is dropped for the reason job.TermsAffinity documents.
//
// Best-effort. A repository with no readable history yields nothing, and a partition
// decided without this evidence is the ordinary case rather than a failure.
func leaseAffinity(ctx context.Context, m *magus.Magus, seeds []string) []jobs.TermsAffinity {
	if len(seeds) == 0 {
		return nil
	}
	out, err := m.Affinity(ctx, types.HistoryMetricsOptions{Commits: leaseAffinityCommits})
	if err != nil {
		return nil
	}
	var pairs []jobs.TermsAffinity
	for _, pair := range out.Pairs {
		if !pair.Hidden {
			continue
		}
		mine, theirs := pair.A, pair.B
		if !slices.Contains(seeds, mine) {
			mine, theirs = pair.B, pair.A
		}
		if !slices.Contains(seeds, mine) || slices.Contains(seeds, theirs) {
			continue
		}
		pairs = append(pairs, jobs.TermsAffinity{Project: mine, With: theirs, Commits: pair.Count})
	}
	return pairs
}
