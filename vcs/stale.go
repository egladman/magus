package vcs

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/egladman/magus/types"
)

// StaleOutput is what a branch's range owes: the projects to regenerate, and the commit a
// fold of their outputs rewrites.
type StaleOutput struct {
	Base, Head string
	// Projects are the owing projects, sorted; empty when the range owes nothing.
	Projects []string
	// Last is the newest commit in the range that changed an owing project's declared
	// source, "" when nothing is owed.
	Last string
}

// StaleOutputs reads what base..head owes: each project generates accepts whose declared
// source the range changes while none of its declared outputs moves. It is computed from
// the range and the declarations alone, so an aborted rebase, a dropped commit or a jj
// rewrite needs no record. An error means unknown, never that nothing is owed.
func StaleOutputs(ctx context.Context, drv types.RangeReporter, dir, base, head string, classify func(context.Context, []string) ([]types.FileEntry, error), generates func(project string) bool) (StaleOutput, error) {
	owed := StaleOutput{Base: base, Head: head}
	changed, err := drv.RangeFiles(ctx, dir, base, head, nil)
	if err != nil {
		return owed, fmt.Errorf("read the range %s..%s (if %s is not this repository's base, set vcs.base_ref in magus.yaml or MAGUS_VCS_BASE_REF): %w", base, head, base, err)
	}
	if len(changed) == 0 {
		return owed, nil
	}
	files, err := classify(ctx, changed)
	if err != nil {
		return owed, fmt.Errorf("classify the range %s..%s: %w", base, head, err)
	}
	owed.Projects = slices.DeleteFunc(types.StaleSourceProjects(files), func(p string) bool { return !generates(p) })
	if len(owed.Projects) == 0 {
		return owed, nil
	}
	var sources []string
	for _, f := range files {
		if f.Role == "source" && slices.ContainsFunc(f.SourceOf, func(p string) bool { return slices.Contains(owed.Projects, p) }) {
			sources = append(sources, f.Path)
		}
	}
	commits, err := drv.RangeCommits(ctx, dir, base, head, sources)
	if err != nil {
		return owed, fmt.Errorf("find the commits of %s..%s that changed %s: %w", base, head, strings.Join(owed.Projects, " "), err)
	}
	if len(commits) == 0 {
		return owed, fmt.Errorf("the range %s..%s changed %s, yet no commit in it names those sources", base, head, strings.Join(sources, " "))
	}
	owed.Last = commits[0].ID
	return owed, nil
}
