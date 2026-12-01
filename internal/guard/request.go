package guard

import (
	"cmp"
	"path/filepath"
	"regexp"

	"github.com/egladman/magus/types"
)

// buzzMeasures are what an agent's Buzz programs on one line start and write. A program
// is read when the line carries it inline or runs it from outside the workspace. A
// workspace's own scripts are reviewed in the diff.
type buzzMeasures struct {
	spawns        []types.CommandSpawn
	computedSpawn bool
	writes        []string
	computedWrite bool
}

func measureBuzz(command string, d Dialect, dir string, at location) buzzMeasures {
	var m buzzMeasures
	start := cmp.Or(dir, at.dir, at.workspace)
	for _, program := range agentBuzzPrograms(command, d, start, at) {
		m.computedSpawn = m.computedSpawn || computesSpawn(program)
		for _, line := range buzzSpawns(program) {
			w := measureLineWrites(line, DialectBash, start, at)
			m.spawns = append(m.spawns, types.CommandSpawn{Line: line, Writes: w.placed, Unclassified: w.unreadPatch || w.unplaced || w.unclassified})
		}
		writes, computed := buzzFsWrites(program, start)
		m.writes = append(m.writes, writes...)
		m.computedWrite = m.computedWrite || computed
	}
	return m
}

// agentBuzzPrograms are the line's inline Buzz programs, then the scratch scripts it runs
// with `magus buzz`: the ones outside the workspace.
func agentBuzzPrograms(command string, d Dialect, start string, at location) []string {
	programs := inlineBuzzPrograms(command, d)
	for _, run := range scriptRuns(command, d) {
		file := run.path
		if !filepath.IsAbs(file) {
			if start == "" {
				continue
			}
			file = filepath.Join(start, file)
		}
		if _, inside := workspaceRelative(at.workspace, file); inside {
			continue
		}
		body, ok := readScript(file)
		if !ok {
			continue
		}
		if lang := cmp.Or(run.lang, detectScriptLang(file, body)); lang == scriptBuzz {
			programs = append(programs, body)
		}
	}
	return programs
}

// buzzFsWriterRe finds the fs members that create, change or remove a path. The groups
// say which arguments are destinations: the second for a copy or link, both for a rename,
// otherwise the first.
var buzzFsWriterRe = regexp.MustCompile(`\bfs\\(?:(writeFileAtomic|writeFile|writeLines|appendFile|mkdirAll|removeAll|remove|chmod|trimOldest)|(copyFile|copyDir|symlink)|(rename))\s*\(`)

// buzzFsWrites are the absolute paths a Buzz program's fs writers name as literals,
// relative ones placed under start, and whether a writer's destination is computed.
func buzzFsWrites(program, start string) ([]string, bool) {
	var writes []string
	computed := false
	for _, m := range buzzFsWriterRe.FindAllStringSubmatchIndex(program, -1) {
		args, ok := callArguments(program, m[1]-1)
		if !ok {
			computed = true
			continue
		}
		parts := splitArguments(args)
		var at []int
		switch {
		case m[2] >= 0:
			at = []int{0}
		case m[4] >= 0:
			at = []int{1}
		default:
			at = []int{0, 1}
		}
		for _, i := range at {
			if i >= len(parts) {
				computed = true
				continue
			}
			dest := parts[i]
			if label := buzzLabelRe.FindString(dest); label != "" {
				dest = dest[len(label):]
			}
			p, ok := buzzString(dest)
			if !ok || p == "" || !filepath.IsAbs(p) && start == "" {
				computed = true
				continue
			}
			if !filepath.IsAbs(p) {
				p = filepath.Join(start, p)
			}
			writes = append(writes, filepath.Clean(p))
		}
	}
	return writes, computed
}

// buzzAuthoringCommand is agent-authoring's refusal of what the line's Buzz programs
// start and write, read from the measures alone; "" when none reaches a workspace file.
func buzzAuthoringCommand(m buzzMeasures, at location) string {
	switch {
	case writesInWorkspace(m.writes, at):
		return authoringUseSplice + "\nJudged from the fs writes of the Buzz program this line runs."
	case m.computedWrite:
		return authoringComputedFs
	case m.computedSpawn:
		return authoringComputed
	}
	for _, s := range m.spawns {
		judgedAs := "\nJudged as the command the Buzz program starts: `" + s.Line + "`."
		switch {
		case writesInWorkspace(s.Writes, at):
			return authoringUseSplice + judgedAs
		case s.Unclassified:
			return authoringUnclassified + judgedAs
		}
	}
	return ""
}
