package jobs

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/types/release"
)

// Terms is what one job grants its holder: the declared job, and the workspace facts
// magus resolved against it.
//
// CONTEXT, NEVER A STATUS. magus assembles what it holds and a person or an orchestrator
// hands it on; nothing here calls a model and nothing here decides what the holder should do.
//
// IT CARRIES NO PROCEDURE. Taking a job is `magus job exec`'s work to DO, and the fifty
// lines of "run this, then this" that used to render here were a procedure a reader could
// skip, mistype, or half-follow. A command magus can run itself is not documentation.
//
// DETERMINISM IS THE REQUIREMENT, not a nicety. Terms an orchestrating model paraphrases
// diverge between two holders reading one contract, which is what seven hand-typed briefs
// did on 2026-09-09: the gate leaked into every one of them and two units disagreed about
// a dedup key. Two renders of one job are byte-identical or the store has stopped being
// the single statement of the plan.
type Terms struct {
	Lease job.Job `json:"job" yaml:"job"`
	// Evidence is one line per write path the knowledge graph resolved, in declaration
	// order. A path the graph does not know is ABSENT here rather than reported as zero:
	// an unknown blast radius and a blast radius of zero are different facts, and the
	// second one would read as permission to edit freely.
	Evidence []TermsEvidence `json:"evidence,omitempty" yaml:"evidence,omitempty"`
	// GraphCold marks a brief rendered against no graph at all, so empty Evidence reads
	// as "not asked" rather than "asked, and nothing depends on any of this".
	GraphCold bool `json:"graph_cold,omitempty" yaml:"graph_cold,omitempty"`
	// Projects are the workspace projects the write paths reach, the same set
	// `magus affected` computes from those paths. It is what makes the two derived
	// lists below readable: a boundary without the projects it came from is a fence
	// with no map.
	Projects []string `json:"projects,omitempty" yaml:"projects,omitempty"`
	// DerivedDenyPaths is the boundary the WORKSPACE puts on this lease, kept apart from
	// the row's own DenyPaths. Those are what an orchestrator remembered to write
	// down; these hold whether anybody wrote them down or not, which is why a brief
	// that carried only the declared list handed workers a boundary its author's
	// memory had bounded.
	DerivedDenyPaths []TermsBoundary `json:"derived_deny_paths,omitempty" yaml:"derived_deny_paths,omitempty"`
	// WorkspaceCold marks a brief rendered without a loadable workspace, so an empty
	// DerivedDenyPaths reads as "not asked". The row alone carries the criteria, the boundary
	// and the check, and a worker in a tree whose magusfile is mid-edit still needs them.
	WorkspaceCold bool `json:"workspace_cold,omitempty" yaml:"workspace_cold,omitempty"`
	// RegeneratedOutside is what [RegeneratedOutside] finds for the row: outputs a target
	// regenerates from sources the holder may edit, in files the holder may not write.
	RegeneratedOutside []RegeneratedOutput `json:"regenerated_outside,omitempty" yaml:"regenerated_outside,omitempty"`
	// UnrunGates is what [UnrunGates] finds: ci targets over the write paths that nothing
	// the job is graded on runs.
	UnrunGates []UnrunGate `json:"unrun_gates,omitempty" yaml:"unrun_gates,omitempty"`
	// Affinity is the co-change evidence for the lease's projects against projects it
	// does NOT own. A WARNING and never a boundary: the skill reads strong hidden
	// affinity as a reason to reduce parallelism, which is the orchestrator's call to
	// make and not a path this worker is refused.
	Affinity []TermsAffinity `json:"affinity,omitempty" yaml:"affinity,omitempty"`
	// Grouping is the grouping lens over the groups that wrote in the lease's projects: what
	// splitting or chaining work there cost before. Facts for the orchestrator, like
	// Affinity; nil when it was not read.
	Grouping *types.Grouping `json:"grouping,omitempty" yaml:"grouping,omitempty"`
	// Stage is where the workspace's releases stand, from its newest tag. The zero stage is
	// unknown and renders nothing.
	Stage release.Stage `json:"stage" yaml:"stage"`
	// DeletionCandidates are the unreferenced symbols in the write paths, from
	// [UnreferencedInPaths]: findings to finish or delete, never postconditions.
	DeletionCandidates []types.UnreferencedEntry `json:"deletion_candidates,omitempty" yaml:"deletion_candidates,omitempty"`
	// DeletionsLeftOut counts the symbols set aside because their own file names them.
	DeletionsLeftOut int `json:"deletions_left_out,omitempty" yaml:"deletions_left_out,omitempty"`
	// ReferencedOutside are the files outside the write paths that use what they define,
	// from [ReferencedOutside]: findings, never a boundary.
	ReferencedOutside []ReferencedFile `json:"referenced_outside,omitempty" yaml:"referenced_outside,omitempty"`
	// ReferencedOutsideGap says why ReferencedOutside is unknown, such as [NoSymbolIndex];
	// empty when a symbol index answered.
	ReferencedOutsideGap string `json:"referenced_outside_gap,omitempty" yaml:"referenced_outside_gap,omitempty"`
	// TestScope is the narrow test run per project and spell the write paths
	// reach, from [NarrowTestScope].
	TestScope []TestScope `json:"test_scope,omitempty" yaml:"test_scope,omitempty"`
	// Attempts are the lease's tries the store holds, oldest first.
	Attempts []job.Attempt `json:"attempts,omitempty" yaml:"attempts,omitempty"`
	// Record marks terms read from a job record that was never forked, by [RecordTerms].
	Record bool `json:"record,omitempty" yaml:"record,omitempty"`
}

// TermsEvidence is what the knowledge graph knows about one write path: the node it
// resolved to and how many nodes can transitively reach it, the same count
// `magus explain` prints.
type TermsEvidence struct {
	Path        string `json:"path"         yaml:"path"`
	Node        string `json:"node"         yaml:"node"`
	BlastRadius int    `json:"blast_radius" yaml:"blast_radius"`
}

// TermsBoundary is one path the workspace keeps out of a lease's reach, with the
// declaration that keeps it there.
//
// The reason is the load-bearing half. A bare path reads as an arbitrary fence, and a
// worker cannot tell a generated file it should REGENERATE from a file another live
// lease is holding, which are opposite instructions.
type TermsBoundary struct {
	Path   string `json:"path"   yaml:"path"`
	Reason string `json:"reason" yaml:"reason"`
}

// TermsAffinity is one project pair that changes together while the lease owns only one
// side of it, and neither project declares a dependency on the other.
//
// HIDDEN coupling only. A pair that changes together and says so in its declarations is
// the workspace working as designed, and the root project of a monorepo co-changes with
// everything; reporting those turns a warning list into a census. What is worth a
// worker's attention is coupling no declaration would have told it about, which is the
// pair a partition is most likely to have split wrongly.
type TermsAffinity struct {
	Project string `json:"project" yaml:"project"`
	With    string `json:"with"    yaml:"with"`
	Commits int    `json:"commits" yaml:"commits"`
}

// TermsFacts is what the WORKSPACE contributes to a brief: everything [NewTerms] cannot
// derive from the row alone, because it needs a knowledge graph and a loadable workspace.
// The zero value is a brief rendered from the row and nothing else.
type TermsFacts struct {
	Evidence             []TermsEvidence
	GraphCold            bool
	WorkspaceCold        bool
	Projects             []string
	DerivedDenyPaths     []TermsBoundary
	RegeneratedOutside   []RegeneratedOutput
	UnrunGates           []UnrunGate
	Affinity             []TermsAffinity
	Grouping             *types.Grouping
	Stage                release.Stage
	DeletionCandidates   []types.UnreferencedEntry
	DeletionsLeftOut     int
	ReferencedOutside    []ReferencedFile
	ReferencedOutsideGap string
	TestScope            []TestScope
	Attempts             []job.Attempt
}

// NewTerms renders one job's terms: the job itself, plus what the workspace contributed.
func NewTerms(row job.Job, facts TermsFacts) Terms {
	return Terms{
		Lease:                row,
		Evidence:             facts.Evidence,
		GraphCold:            facts.GraphCold,
		WorkspaceCold:        facts.WorkspaceCold,
		Projects:             facts.Projects,
		DerivedDenyPaths:     facts.DerivedDenyPaths,
		RegeneratedOutside:   facts.RegeneratedOutside,
		UnrunGates:           facts.UnrunGates,
		Affinity:             facts.Affinity,
		Grouping:             facts.Grouping,
		Stage:                facts.Stage,
		DeletionCandidates:   facts.DeletionCandidates,
		DeletionsLeftOut:     facts.DeletionsLeftOut,
		ReferencedOutside:    facts.ReferencedOutside,
		ReferencedOutsideGap: facts.ReferencedOutsideGap,
		TestScope:            facts.TestScope,
		Attempts:             facts.Attempts,
	}
}

// Guidance renders optional steps for the selected model without changing the job.
func Guidance(row job.Job, models map[string]config.AgentModel) string {
	id := row.Agent.RequestedModel().ID
	if row.ModelTier != nil {
		id = cmp.Or(row.ModelTier.Model, id)
	}
	if enabled := models[id].Guided; id == "" || enabled == nil || !*enabled {
		return ""
	}
	var steps []string
	if row.Rejection != nil {
		steps = append(steps, "Start with the latest rejection. Check each reported violation before resubmitting.")
	}
	if row.ReadOnly {
		steps = append(steps, "Leave files unchanged. Cite the evidence for each finding and name any missing input.")
	} else {
		steps = append(steps, "Match each proposed edit to a write path. Stop and report any required path outside the lease.")
		if row.Validation != "" {
			steps = append(steps, "Verify the final edit with "+row.Validation)
		}
	}
	if len(row.Postconditions) > 0 {
		steps = append(steps, "Compare the result with each postcondition. Report any condition you could not verify.")
	}
	var s strings.Builder
	writeList(&s, "guided steps", steps)
	return s.String()
}

// String renders the terms. The order is fixed and nothing outside it is printed: a
// section with nothing in it is dropped, so a holder never reads a heading that grants it
// room the job did not.
//
// The narrowest section is the check, and it is the whole point of rendering at all.
// Naming one check and no others is what stops `ci` leaking into every job's terms.
func (b Terms) String() string {
	var s strings.Builder
	fmt.Fprintf(&s, "job: %s\nkind: %s\n", b.Lease.ID, b.Lease.Kind())
	if t := b.Lease.ModelTier; t != nil {
		fmt.Fprintf(&s, "model tier: %s\nskills: %s\n", t, t.Skills)
	}
	if a := b.Lease.Agent; a != nil && a.Worker.Type == job.WorkerTypeNew {
		fmt.Fprintf(&s, "worker: new, since %s\n", a.Worker.Reason)
	}
	if b.Lease.Delivery != "" {
		fmt.Fprintf(&s, "delivery: %s\n", deliveryLine(b.Lease))
	}

	writeList(&s, "interface", interfaceLines(b.Lease.Postconditions))
	writeBlock(&s, "task", b.Lease.Instructions())
	writeAttempts(&s, b.Lease, job.NewAttempts(b.Attempts))
	writeList(&s, "may break", b.Lease.Breaks)
	if b.Stage.Known() {
		writeList(&s, "release stage", []string{stageLine(b.Stage)})
	}
	writeList(&s, deletionHeading, deletionLines(b.DeletionCandidates, b.DeletionsLeftOut))
	writeList(&s, "write paths", cutPaths(b.Lease.Paths.Write, b.everyPath()))
	writeList(&s, "deny paths", cutPaths(b.Lease.Paths.Deny, b.everyPath()))
	writeList(&s, referencedHeading, referencedLines(b.ReferencedOutside, b.ReferencedOutsideGap))
	writeList(&s, "projects", b.Projects)

	switch {
	case b.WorkspaceCold:
		writeList(&s, "deny paths the workspace declares",
			[]string{"none: this workspace would not load, so nothing was derived from it"})
	case len(b.DerivedDenyPaths) > 0:
		lines := make([]string, len(b.DerivedDenyPaths))
		for i, d := range b.DerivedDenyPaths {
			lines[i] = fmt.Sprintf("%s: %s", d.Path, d.Reason)
		}
		writeList(&s, "deny paths the workspace declares", lines)
	}
	writeList(&s, regeneratedHeading, regeneratedLines(b.RegeneratedOutside))
	writeList(&s, unrunHeading, unrunLines(b.UnrunGates))
	writeList(&s, testScopeHeading, testScopeLines(b.TestScope))

	if len(b.Affinity) > 0 {
		lines := make([]string, len(b.Affinity))
		for i, a := range b.Affinity {
			lines[i] = fmt.Sprintf("%s changes with %s in %d commits, and neither declares a dependency on the other", a.Project, a.With, a.Commits)
		}
		writeList(&s, "affinity warnings", lines)
	}
	if b.Grouping != nil {
		writeList(&s, "grouping history", groupingLines(*b.Grouping))
	}

	switch {
	case b.GraphCold:
		writeList(&s, "graph evidence", []string{fmt.Sprintf("none: the knowledge graph is cold (%s)", hint.GraphBuild.String())})
	case len(b.Evidence) > 0:
		lines := make([]string, len(b.Evidence))
		for i, e := range b.Evidence {
			lines[i] = fmt.Sprintf("%s -> %s, blast radius %d", e.Path, e.Node, e.BlastRadius)
		}
		writeList(&s, "graph evidence", lines)
	}

	writeBlock(&s, "the only check you run", b.Lease.Validation)
	// A live job's postconditions print graded after its terms; a record has no grade.
	if b.Record {
		writeList(&s, "postconditions", postconditionLines(b.Lease))
	}
	writeList(&s, "depends on", b.Lease.DependsOn)
	return s.String()
}

// A path list longer than pathsShownWhole prints its first pathsShownCut and a count of
// the rest.
const (
	pathsShownWhole = 12
	pathsShownCut   = 5
)

// cutPaths is paths as a terms section lists them, with next, the command that prints
// every one, after a cut list.
func cutPaths(paths []string, next string) []string {
	if len(paths) <= pathsShownWhole {
		return paths
	}
	lines := slices.Clone(paths[:pathsShownCut])
	return append(lines, fmt.Sprintf("%d more not shown", len(paths)-pathsShownCut), "next: "+next)
}

// everyPath is the command that prints every path of the terms.
func (b Terms) everyPath() string {
	if b.Record {
		return hint.DescribeJob.With("--stdin", "-o", "json", "<", "<record>")
	}
	return hint.DescribeJob.With(b.Lease.ID, "-o", "json")
}

// postconditionLines is one line per postcondition of row, its own check first. A line
// names the id, the kind and the expectation, then the command, paths or symbols.
func postconditionLines(row job.Job) []string {
	postconditions := row.EffectivePostconditions()
	lines := make([]string, 0, len(postconditions))
	for _, g := range postconditions {
		line := fmt.Sprintf("%s: %s", g.ID, g.Kind)
		if g.Expect != "" {
			line += " " + string(g.Expect)
		}
		switch {
		case g.Kind == job.PostconditionKindCheck:
			line += ": " + renderPostconditionCheck(g)
		case len(g.Paths) > 0:
			line += ": " + strings.Join(g.Paths, ", ")
		case len(g.Symbols) > 0:
			line += ": " + strings.Join(g.Symbols, ", ")
		}
		lines = append(lines, line)
	}
	return lines
}

// RecordOutput is `magus describe job --stdin` as a record: the terms, and the problems a
// fork would refuse the record for.
type RecordOutput struct {
	Terms    `yaml:",inline"`
	Problems types.JobProblems `json:"problems,omitempty" yaml:"problems,omitempty"`
}

// RecordTerms reads one job record from r as `magus job fork --stdin` reads it, and renders
// the job it declares. It stores nothing and reads no workspace. The problems are what a
// fork would refuse; an error is a record that does not read as a job at all.
func RecordTerms(r io.Reader) (Terms, types.JobProblems, error) {
	d, _, err := decodeDeclaration(r)
	if err != nil && d.ID == "" {
		return Terms{}, nil, err
	}
	row := job.Job{ID: d.ID}
	d.Apply(&row)
	row.Validation = validationLine(row)
	return Terms{Lease: row, Record: true}, declarationProblems(d), nil
}

const testScopeHeading = "narrow test scope"

func testScopeLines(scopes []TestScope) []string {
	lines := make([]string, len(scopes))
	for i, sc := range scopes {
		files := strings.Join(sc.Files, ", ")
		if sc.Whole != "" {
			lines[i] = fmt.Sprintf("%s: not narrowed: %s (%s)", cmp.Or(sc.Project, "no project"), sc.Whole, files)
			continue
		}
		lines[i] = fmt.Sprintf("%s %s %s (%s)", sc.Project, sc.Op, strings.Join(sc.Operands, " "), files)
	}
	return lines
}

// deliveryLine says how row's work is delivered, and onto which branch when
// it is stacked.
func deliveryLine(row job.Job) string {
	if row.Delivery == job.DeliveryStacked {
		return fmt.Sprintf("%s on %s", row.Delivery, row.ParentHead)
	}
	return row.Delivery
}

// interfaceLines is one entry per symbol postcondition: what the job must leave behind, as the
// signature the fork froze. It leads the terms because the contract a holder implements
// is the part the rest of the brief only bounds.
func interfaceLines(postconditions []job.Postcondition) []string {
	var lines []string
	for _, g := range postconditions {
		if g.Kind != job.PostconditionKindSymbol {
			continue
		}
		line := fmt.Sprintf("%s (%s)", strings.Join(g.Symbols, ", "), string(g.Expect))
		if g.Signature != "" {
			line += ": " + g.Signature
		}
		lines = append(lines, line)
		if d := strings.TrimSpace(g.Description); d != "" {
			lines = append(lines, "  "+d)
		}
	}
	return lines
}

// maxUnmetShown caps the unmet postconditions the newest previous attempt lists.
const maxUnmetShown = 5

// writeAttempts writes which attempt the holder is on and what the attempts before it left:
// the newest in full, so the next holder starts from what failed and never from a
// transcript, and each older one in a line, newest first. A first attempt with no cap writes
// nothing.
func writeAttempts(s *strings.Builder, row job.Job, tries job.Attempts) {
	if r := row.Rejection; r != nil && row.State != job.StatePass && max(1, r.Submission) == tries.Live(row.ID).Submission() {
		writeFeedback(s, "rejection feedback", row.ID, r.Violations)
	} else {
		for _, a := range slices.Backward(tries[row.ID]) {
			if n := len(a.Status.Rejections); n > 0 {
				writeFeedback(s, fmt.Sprintf("attempt %d, rejected submission %d", a.N, n), row.ID, a.Status.Rejections[n-1].Violations)
				break
			}
		}
	}
	if n := tries.LiveN(row.ID); n > 1 || row.MaxAttempts > 0 {
		line := fmt.Sprintf("attempt %d", n)
		if row.MaxAttempts > 0 {
			line += fmt.Sprintf(" of %d", row.MaxAttempts)
		}
		fmt.Fprintf(s, "\n%s\n", line)
	}
	prior := tries.Prior(row.ID)
	if len(prior) == 0 {
		return
	}
	newest := prior[len(prior)-1]
	lines := append([]string{priorSummary(newest)}, priorDetail(newest)...)
	const previousAttemptsShown = 3
	start := max(0, len(prior)-previousAttemptsShown)
	for _, p := range slices.Backward(prior[start : len(prior)-1]) {
		lines = append(lines, fmt.Sprintf("%s, %s", priorSummary(p), retryLine(p.Status.Retry)))
	}
	if start > 0 {
		lines = append(lines, fmt.Sprintf("%d older attempts: %s -o json", start, hint.DescribeJob.With(row.ID)))
	}
	writeList(s, "previous attempts", lines)
}

// Keep terminal output and long histories out of the worker's context.
func writeFeedback(s *strings.Builder, heading, id string, violations []string) {
	const limit = 3
	fmt.Fprintf(s, "\n%s\n", heading)
	for _, v := range violations[:min(limit, len(violations))] {
		fmt.Fprintf(s, "  %.240s\n", firstLine(v))
	}
	fmt.Fprintf(s, "  full record: %s -o json\n", hint.DescribeJob.With(id))
}

// priorSummary is one ended attempt in a line: how it ended, at which tier, and how much
// more work and room it was given on the way.
func priorSummary(a job.Attempt) string {
	p := a.Status
	line := fmt.Sprintf("attempt %d: %s", a.N, p.State)
	if p.EndReason != "" {
		line += fmt.Sprintf(" (%s)", p.EndReason)
	}
	if p.ModelTier != "" {
		line += ", tier " + p.ModelTier
	}
	return line + fmt.Sprintf(", %d rework round(s), %d widening(s)", p.ReworkRounds, p.Widenings)
}

// priorDetail is what the newest ended attempt left for the next holder, indented under its
// summary, ending with its retry verdict.
func priorDetail(a job.Attempt) []string {
	p := a.Status
	var risks []string
	if p.Result != nil {
		risks = p.Result.Unresolved.Risks[:min(len(p.Result.Unresolved.Risks), maxFolded)]
	}
	var lines []string
	if len(p.Unmet) > 0 {
		ids := make([]string, 0, maxUnmetShown)
		for _, g := range p.Unmet[:min(len(p.Unmet), maxUnmetShown)] {
			ids = append(ids, g.ID)
		}
		line := "  unmet: " + strings.Join(ids, ", ")
		if more := len(p.Unmet) - len(ids); more > 0 {
			line += fmt.Sprintf(" and %d more", more)
		}
		lines = append(lines, line)
	}
	for _, v := range p.Violations {
		lines = append(lines, "  violation: "+firstLine(v))
	}
	for _, r := range risks {
		lines = append(lines, "  unresolved risk: "+firstLine(r))
	}
	for _, d := range p.Denials {
		line := "  denied: " + d.Rule
		if reason := firstLine(d.Reason); reason != "" {
			line += ": " + reason
		}
		lines = append(lines, line)
	}
	if !p.DenialsKnown {
		lines = append(lines, "  (denials unknown: the trail was rotated)")
	}
	for _, ref := range p.FailingRefs {
		lines = append(lines, fmt.Sprintf("  failed run: reopen with `%s`", hint.QueryOutput.With(ref)))
	}
	return append(lines, "  "+retryLine(p.Retry))
}

// retryLine is an attempt's retry verdict as describe prints it.
func retryLine(v job.RetryVerdict) string {
	if v.Retryable {
		return "retryable"
	}
	line := "not retryable until " + string(cmp.Or(v.Change, job.RetryAfterPerson))
	if v.Reason != "" {
		line += ": " + firstLine(v.Reason)
	}
	return line
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}

func stageLine(s release.Stage) string {
	line := "newest release " + s.Tag
	if s.Major == 0 {
		line += ": below 1.0 a major floor ships as a minor release"
	}
	return line
}

// writeBlock emits a heading and a verbatim body. Verbatim is deliberate for the criteria:
// acceptance criteria the orchestrator wrote are the contract, and reflowing them is the
// paraphrase this whole type exists to remove.
func writeBlock(s *strings.Builder, heading, body string) {
	if strings.TrimSpace(body) == "" {
		return
	}
	fmt.Fprintf(s, "\n%s\n%s\n", heading, strings.TrimRight(body, "\n"))
}

func writeList(s *strings.Builder, heading string, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(s, "\n%s\n", heading)
	for _, it := range items {
		fmt.Fprintf(s, "  %s\n", it)
	}
}
