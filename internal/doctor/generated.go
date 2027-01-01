package doctor

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/types"
	"github.com/egladman/magus/types/check"
	"github.com/egladman/magus/vcs"
)

const (
	generatedPlacementCheck = "generated-placement"
	generatedDir            = "gen"

	// A generator signs the top of its file. A marker further down belongs to a file
	// about generators, such as a template.
	markerLines = 5
	markerBytes = 4 << 10
)

// generatedMarker is Go's "Code generated ... DO NOT EDIT." line under any comment syntax.
var generatedMarker = regexp.MustCompile(`^\W*Code generated .*DO NOT EDIT\.?\W*$`)

// checkGeneratedPlacement is MGS1086. An output the VCS ignores is a build result nobody
// commits, and an editsExistingSource write is a source, so neither is reported.
func (r *runner) checkGeneratedPlacement(ctx context.Context, projects []*types.Project) check.Check {
	skipped := func(why string) check.Check {
		return check.Check{Name: generatedPlacementCheck, Status: check.OK, Evidence: check.EvidenceUnknown, Message: why + "; skipped"}
	}
	res, err := vcs.Resolve(ctx, r.root, "", r.ws.VCSOptions())
	if err != nil || res.VCS == nil {
		return skipped("no VCS to tell a committed file from a build result")
	}
	tracked, err := res.VCS.TrackedFiles(ctx, r.root, []string{"."})
	if errors.Is(err, types.ErrVCSUnsupported) {
		return skipped(res.Name + " cannot report tracked files")
	}
	if err != nil {
		return skipped("could not list tracked files: " + err.Error())
	}
	for i, f := range tracked {
		tracked[i] = filepath.ToSlash(f)
	}

	p := &placement{allow: r.opts.cfg.Generated.Allow, used: map[int]bool{}}
	outputs := p.strayOutputs(projects, tracked)
	ignored, err := res.VCS.IgnoredFiles(ctx, r.root, unwrittenPatterns(outputs))
	if err != nil {
		return skipped("could not tell a build result from a file to commit: " + err.Error())
	}
	outputs = slices.DeleteFunc(outputs, func(o strayOutput) bool {
		return len(o.files) == 0 && slices.Contains(ignored, o.glob.Pattern)
	})

	declared := map[string]bool{}
	var details []string
	for _, o := range outputs {
		details = append(details, o.String())
		for _, f := range o.files {
			declared[f] = true
		}
	}
	for _, f := range tracked {
		if declared[f] || underGen(path.Dir(f)) || !carriesMarker(filepath.Join(r.root, filepath.FromSlash(f))) || p.allows(f) {
			continue
		}
		details = append(details, f+": carries a generator's marker")
	}
	strays := len(details)
	details = append(details, p.unused()...)
	if len(details) == 0 {
		return check.Check{Name: generatedPlacementCheck, Status: check.OK, Message: "every generated file is under a gen folder or a path generated.allow names"}
	}
	slices.Sort(details)
	message := fmt.Sprintf("%d generated.allow entr(ies) excuse nothing (see %s)", len(details), types.CodeURL(types.GeneratedOutsideGen))
	if strays > 0 {
		message = fmt.Sprintf("%d generated output(s) or file(s) sit outside a gen folder, where a person edits one by hand and the next run undoes it; "+
			"write it under gen/, or name its path in generated.allow (see %s)", strays, types.CodeURL(types.GeneratedOutsideGen))
	}
	return check.Check{Name: generatedPlacementCheck, Status: check.Advice, Message: message, Details: details}
}

// placement decides whether a path may hold a generated file. used holds the index of each
// allow entry that excused one.
type placement struct {
	allow []config.GeneratedPath
	used  map[int]bool
}

// allows reports whether magus itself chose the path or the workspace names it.
func (p *placement) allows(name string) bool {
	if types.IsMagusMaintained(name) || path.Base(name) == "MAGUS.md" {
		return true
	}
	found := false
	for i, a := range p.allow {
		if a.Path == name || (types.Glob{Pattern: a.Path}).Match(name) {
			p.used[i], found = true, true
		}
	}
	return found
}

// unused describes each allow entry that excused no file.
func (p *placement) unused() []string {
	var out []string
	for i, a := range p.allow {
		if !p.used[i] {
			out = append(out, fmt.Sprintf("generated.allow %q (%s) excuses nothing; remove it", a.Path, a.Reason))
		}
	}
	return out
}

func underGen(dir string) bool {
	return slices.Contains(strings.Split(dir, "/"), generatedDir)
}

// strayOutput is one ctx.writesFiles pattern that writes outside gen. files are the
// tracked files it wrote there, empty when it matches no tracked file at all.
type strayOutput struct {
	target string
	glob   types.Glob
	files  []string
}

func (o strayOutput) String() string {
	switch len(o.files) {
	case 0:
		return fmt.Sprintf("%s: writes %q, which no ignore rule covers", o.target, o.glob)
	case 1:
		return fmt.Sprintf("%s: writes %s", o.target, o.files[0])
	}
	return fmt.Sprintf("%s: writes %q: %d tracked files, such as %s", o.target, o.glob, len(o.files), o.files[0])
}

func (p *placement) strayOutputs(projects []*types.Project, tracked []string) []strayOutput {
	var out []strayOutput
	for _, project := range projects {
		for target, refs := range project.TargetOutputs {
			for _, ref := range refs {
				o := strayOutput{target: fmt.Sprintf("%s:%s", project.Path, target), glob: ref.Rooted(project.Path)}
				matched := false
				for _, f := range tracked {
					if !o.glob.Match(f) {
						continue
					}
					matched = true
					if !underGen(path.Dir(f)) && !p.allows(f) {
						o.files = append(o.files, f)
					}
				}
				// With no file to judge, the pattern stands in for one. Its last segment
				// counts, since a pattern may name the folder.
				unwritten := !matched && !underGen(o.glob.Pattern) && !p.allows(o.glob.Pattern)
				if len(o.files) > 0 || unwritten {
					out = append(out, o)
				}
			}
		}
	}
	return out
}

// unwrittenPatterns are the outputs with no tracked file. The VCS reads each as a path: a
// rule ignoring dist/ covers the path "dist/**" too, before anything is built.
func unwrittenPatterns(outputs []strayOutput) []string {
	var out []string
	for _, o := range outputs {
		if len(o.files) == 0 {
			out = append(out, o.glob.Pattern)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// carriesMarker reports whether a generator signed file's first lines. A symlink is
// skipped, since its target is tracked under its own path or lies outside the workspace.
// A file deleted from the work tree carries nothing.
func carriesMarker(file string) bool {
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(file)
	if err != nil {
		return false
	}
	defer f.Close()
	lines := bufio.NewScanner(io.LimitReader(f, markerBytes))
	for n := 0; n < markerLines && lines.Scan(); n++ {
		if generatedMarker.Match(lines.Bytes()) {
			return true
		}
	}
	return false
}
