package report

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/egladman/magus/libs/safetyscissors/journal"
)

// RunRef is one target result and the output ref it left. Target is the journal's
// step name, charms included.
type RunRef struct {
	Target  string `json:"target"           yaml:"target"`
	Project string `json:"project"          yaml:"project"`
	Status  string `json:"status,omitempty" yaml:"status,omitempty"`
	Ref     string `json:"ref"              yaml:"ref"`
}

// ResultRefs collects the output ref of every target result the invocation's journal
// records, in the order the results arrive.
type ResultRefs struct {
	mu   sync.Mutex
	refs []RunRef
}

// Handle keeps r's output ref when r is a run; it is a recorder.Sink. A ref seen
// twice stays under the run that first named it.
func (c *ResultRefs) Handle(_ context.Context, r journal.Record) {
	run, ok := r.Run()
	if !ok || run.Ref == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if slices.ContainsFunc(c.refs, func(k RunRef) bool { return k.Ref == run.Ref }) {
		return
	}
	c.refs = append(c.refs, RunRef{Target: run.Target, Project: run.Project, Status: string(run.Status), Ref: run.Ref})
}

// List is the refs collected so far, in arrival order. A nil collector holds none.
func (c *ResultRefs) List() []RunRef {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.refs)
}

// ResultStatuses collects the journal status of the asked target's result,
// by project. A dependency's result is left out.
type ResultStatuses struct {
	target string
	mu     sync.Mutex
	status map[string]string
}

// NewResultStatuses collects the results of target.
func NewResultStatuses(target string) *ResultStatuses {
	return &ResultStatuses{target: target, status: map[string]string{}}
}

// Handle keeps the status of the asked target's run; it is a recorder.Sink.
func (c *ResultStatuses) Handle(_ context.Context, r journal.Record) {
	run, ok := r.Run()
	if !ok || run.Status == "" {
		return
	}
	// The journal names a charmed step "target:charm,...".
	if name, _, _ := strings.Cut(run.Target, ":"); name != c.target {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status[run.Project] = string(run.Status)
}

// Of is the project's result status, empty when none arrived. A nil collector
// reports nothing.
func (c *ResultStatuses) Of(project string) string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status[project]
}

// RefLines is what a successful `-s` run prints in place of every other line. One
// line per ref names its run:
//
//	[pass] lint libs/conventions  oute1d40e978ba1
//
// Lines group by target in first-arrival order, a blank line between groups. The ref
// stays last, so a double-click selects exactly it. "" for no refs.
func RefLines(refs []RunRef) string {
	var order []string
	byTarget := map[string][]RunRef{}
	statusWidth, runWidth := 0, 0
	for _, r := range refs {
		if _, seen := byTarget[r.Target]; !seen {
			order = append(order, r.Target)
		}
		byTarget[r.Target] = append(byTarget[r.Target], r)
		statusWidth = max(statusWidth, len(r.Status))
		runWidth = max(runWidth, len(runName(r)))
	}
	groups := make([]string, 0, len(order))
	for _, target := range order {
		var b strings.Builder
		for _, r := range byTarget[target] {
			pad := strings.Repeat(" ", statusWidth-len(r.Status))
			fmt.Fprintf(&b, "[%s]%s %-*s  %s\n", r.Status, pad, runWidth, runName(r), r.Ref)
		}
		groups = append(groups, strings.TrimSuffix(b.String(), "\n"))
	}
	return strings.Join(groups, "\n\n")
}

func runName(r RunRef) string { return r.Target + " " + r.Project }

// RunArtifact is one file the run produced, with the classification `magus describe
// file` would give it. Role rides along because "where did the build put it" and "is
// this thing generated" are the two questions an agent asks in sequence, and
// answering only the first leaves it to guess the second.
type RunArtifact struct {
	Path string `json:"path"           yaml:"path"`
	Glob string `json:"glob"           yaml:"glob"`
	Role string `json:"role,omitempty" yaml:"role,omitempty"`
}

// RunProject is one project's slice of the run. Artifacts and Value are per
// project because a run fans out: a single flat list could not say which project
// produced which file, and a single value would be meaningless for a multi-project
// run.
type RunProject struct {
	Path string `json:"path" yaml:"path"`
	// Status is the journal's result: pass, cached or permitted.
	// Permitted passed only by a deviation ledger. A dry run has none.
	Status string `json:"status,omitempty" yaml:"status,omitempty"`
	// Value is what the target returned (str or [str]), absent for a `> void`
	// target. Replayed from the cache entry on a hit, so it is present whether or
	// not this invocation actually executed the target.
	Value     any           `json:"value,omitempty"     yaml:"value,omitempty"`
	Artifacts []RunArtifact `json:"artifacts,omitempty" yaml:"artifacts,omitempty"`
}

// RunOutput is the structured result of `magus run <target>`.
type RunOutput struct {
	Target   string       `json:"target"           yaml:"target"`
	Charms   []string     `json:"charms,omitempty" yaml:"charms,omitempty"`
	DryRun   bool         `json:"dry_run"          yaml:"dry_run"`
	Count    int          `json:"count"            yaml:"count"`
	Projects []RunProject `json:"projects"         yaml:"projects"`
	// Permitted counts targets that passed only by a deviation ledger.
	Permitted int `json:"permitted,omitempty" yaml:"permitted,omitempty"`
	// UndeclaredSeeds names the projects an affected run selected ONLY through changed
	// files no project declares (MGS1028): targets whose answer could not have moved.
	// Absent rather than empty when there are none, so a consumer counting the debt can
	// tell "none" from "not reported".
	UndeclaredSeeds []string `json:"undeclared_seeds,omitempty" yaml:"undeclared_seeds,omitempty"`
	// Refs is every result the run recorded with an output ref, dependencies included,
	// in arrival order. Projects cannot name the child targets a target fans out to.
	Refs []RunRef `json:"refs,omitempty" yaml:"refs,omitempty"`
}
