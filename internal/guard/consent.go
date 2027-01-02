package guard

import (
	"cmp"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/egladman/magus/internal/config"
	"github.com/egladman/magus/internal/hint"
	"github.com/egladman/magus/libs/xdg"
)

// Every call the hook judges is an agent's, so one that could change the person's settings
// is refused. That is only as strong as the rule protecting the hook's wiring.

// settingsFolder is the folder holding the person's own magus settings.
type settingsFolder struct {
	dir, resolved string
}

// personSettings is the zero settingsFolder, which protects nothing, when the config
// directory is unknown.
func personSettings() settingsFolder {
	base, err := xdg.ConfigDir()
	if err != nil {
		return settingsFolder{}
	}
	dir := filepath.Join(base, "magus")
	return settingsFolder{dir: dir, resolved: canonicalPath(dir)}
}

func (f settingsFolder) file() string { return filepath.Join(f.dir, config.Filename) }

// protects reports whether a write to p lands in the folder, through a symlink or another
// hard link to the settings file too.
func (f settingsFolder) protects(p string) bool {
	if f.dir == "" || !filepath.IsAbs(p) {
		return false
	}
	if within(filepath.Clean(p), f.dir) || within(canonicalPath(p), f.resolved) {
		return true
	}
	at, err := os.Stat(p)
	if err != nil {
		return false
	}
	own, err := os.Stat(f.file())
	return err == nil && os.SameFile(at, own)
}

// holds reports whether moving, removing or linking p takes the folder with it.
func (f settingsFolder) holds(p string) bool {
	if f.protects(p) {
		return true
	}
	return f.dir != "" && filepath.IsAbs(p) && (within(f.dir, filepath.Clean(p)) || within(f.resolved, canonicalPath(p)))
}

// spelled reports whether text names the folder, as a program building a path to it does.
func (f settingsFolder) spelled(text string) bool {
	if f.dir == "" {
		return false
	}
	names := []string{f.dir, f.resolved}
	if rel, err := filepath.Rel(userHome(), f.dir); err == nil && filepath.IsLocal(rel) {
		names = append(names, rel)
	}
	return slices.ContainsFunc(names, func(n string) bool { return strings.Contains(text, n) })
}

// settingsMove matches text that sets the variable the settings folder is found by.
var settingsMove = regexp.MustCompile(`\b(XDG_CONFIG_HOME|HOME)\b["']?\s*[:=]`)

// consentCheck is one call held against the person's settings.
type consentCheck struct {
	folder  settingsFolder
	dialect Dialect
	// at locates the session, and dir is where the call runs.
	at  location
	dir string
}

func newConsentCheck(d Dialect, at location, dir string) consentCheck {
	return consentCheck{folder: personSettings(), dialect: d, at: at, dir: cmp.Or(dir, at.dir, at.workspace)}
}

// denyWrite refuses a file write of text that reaches the settings, or points the hook at
// others.
func (c consentCheck) denyWrite(file string, write writeFields) denial {
	texts := make([]string, 0, 2+len(write.Edits))
	texts = append(texts, write.Content, write.NewText)
	for _, e := range write.Edits {
		texts = append(texts, e.NewText)
	}
	switch {
	case c.folder.protects(resolvePath(c.dir, file)):
		return c.refusal("this write")
	case hookWiringSubject(c.at.workspace, file) != "" && settingsMove.MatchString(strings.Join(texts, "\n")):
		return c.movedRefusal(file)
	}
	return denial{}
}

// denyTool refuses a call to one of magus's own tools whose script or paths do what
// denyCommand or denyWrite refuses.
func (c consentCheck) denyTool(tool string, input map[string]any, root string) denial {
	if hint.ToolName(tool) == hint.ToolClient {
		script := valueString(input["script"])
		if script == "" {
			data, _ := readClientScript(root, valueString(input["path"]))
			script = string(data)
		}
		return c.denyProgram(script, 0)
	}
	if hint.ToolName(tool) != hint.ToolSplice {
		return denial{}
	}
	texts := textsIn(input)
	joined := strings.Join(texts, "\n")
	for _, t := range texts {
		if strings.ContainsAny(t, "\n\x00") {
			continue
		}
		if d := c.denyWrite(resolvePath(cmp.Or(root, c.dir), t), writeFields{Content: joined}); d.refused() {
			return d
		}
	}
	return denial{}
}

// textsIn is every string held anywhere in a tool's input.
func textsIn(v any) []string {
	var out []string
	switch v := v.(type) {
	case string:
		return []string{v}
	case []any:
		for _, e := range v {
			out = append(out, textsIn(e)...)
		}
	case map[string]any:
		for _, e := range v {
			out = append(out, textsIn(e)...)
		}
	}
	return out
}

// maxConsentDepth bounds a program that starts a line that runs a program.
const maxConsentDepth = 4

// denyCommand refuses a shell line that reaches the settings, by any route it can be read
// for.
func (c consentCheck) denyCommand(line string) denial { return c.denyLine(line, 0) }

func (c consentCheck) denyLine(line string, depth int) denial {
	if c.folder.dir == "" || depth > maxConsentDepth {
		return denial{}
	}
	if key := userKeySet(line, c.dialect); key != "" {
		return denial{
			Say: fmt.Sprintf("magus workspace: only a person sets %s; ask the person to type this command, or to edit %s.", key, c.folder.file()),
			Why: consentWhy,
		}
	}
	home := userHome()
	wiring := ""
	for _, w := range placedWriteCandidates(line, c.dialect, c.dir, home) {
		target, placed := w.place(home)
		if !placed {
			continue
		}
		if c.folder.protects(target) {
			return c.refusal("this command")
		}
		if hookWiringSubject(c.at.workspace, target) != "" {
			wiring = target
		}
	}
	if wiring != "" && settingsMove.MatchString(line) {
		return c.movedRefusal(wiring)
	}
	for _, w := range removedOrMovedOperands(line, 0, c.dialect, c.dir, home) {
		if target, placed := w.place(home); placed && c.folder.holds(target) {
			return c.refusal("this command")
		}
	}
	for _, t := range transfers(line, c.dialect, c.dir, home) {
		if d := c.denyTransfer(t); d.refused() {
			return d
		}
	}
	for _, program := range agentBuzzPrograms(line, c.dialect, c.dir, c.at) {
		if d := c.denyProgram(program, depth); d.refused() {
			return d
		}
	}
	return denial{}
}

// denyTransfer refuses a copy, move or link that changes the settings folder or links to
// it. One carrying a setting that moves the folder into the hook's wiring is refused too.
func (c consentCheck) denyTransfer(t transfer) denial {
	for _, src := range t.sources {
		if t.links && c.folder.holds(src) {
			return c.refusal("this link")
		}
		if t.dest == "" {
			continue
		}
		landed := filepath.Join(t.dest, filepath.Base(src))
		if c.folder.holds(landed) && c.folder.holds(t.dest) {
			return c.refusal("this command")
		}
		// A copy of a folder's contents lands each entry under dest.
		if rel, err := filepath.Rel(canonicalPath(t.dest), c.folder.resolved); err == nil && filepath.IsLocal(rel) {
			if _, err := os.Stat(filepath.Join(src, rel)); err == nil {
				return c.refusal("this command")
			}
		}
		if hookWiringSubject(c.at.workspace, t.dest) == "" && hookWiringSubject(c.at.workspace, landed) == "" {
			continue
		}
		if body, ok := readScript(src); ok && settingsMove.MatchString(body) {
			return c.movedRefusal(t.dest)
		}
	}
	return denial{}
}

// denyProgram refuses a Buzz program that writes the settings or starts a line that does.
// One that computes a path or a line is refused when its text names the folder.
func (c consentCheck) denyProgram(program string, depth int) denial {
	read := readBuzzProgram(program)
	computed := false
	for _, w := range read.writes {
		if w.computed {
			computed = true
			continue
		}
		if d := c.denyWrite(w.dest, writeFields{Content: program}); d.refused() {
			return d
		}
	}
	for _, s := range read.spawns {
		if s.computed {
			computed = true
			continue
		}
		if d := c.denyLine(s.line, depth+1); d.refused() {
			return d
		}
	}
	if computed && (c.folder.spelled(program) || strings.Contains(program, "user.guard_policy") || strings.Contains(program, "user.knowledge_workspaces")) {
		return c.refusal("this program")
	}
	return denial{}
}

// denyConsentCommand is the consent check for a shell line, or for the magus tool call it
// renders.
func denyConsentCommand(env hookRequest, readOnlyTool bool, at location, dir, line string, d Dialect) denial {
	check := newConsentCheck(d, at, dir)
	switch {
	case readOnlyTool:
		return denial{}
	case env.MCPTool != "":
		return check.denyTool(env.MCPTool, env.MCPInput, env.MCPRoot)
	}
	return check.denyCommand(line)
}

const consentWhy = "That file lists the workspaces whose rules may run in the person's sessions, so changing it is giving their consent for them. " +
	"The guard judges only agents' calls, so one reaching it was not the person's. Reading the file is fine."

func (c consentCheck) refusal(what string) denial {
	return denial{
		Say: fmt.Sprintf("magus workspace: %s reaches %s, the person's own magus settings; ask the person to make the change.", what, c.folder.dir),
		Why: consentWhy,
	}
}

func (c consentCheck) movedRefusal(wiring string) denial {
	return denial{
		Say: fmt.Sprintf("magus workspace: %s would move the person's own magus settings from under the hook, by setting XDG_CONFIG_HOME or HOME; ask the person to make the change.", wiring),
		Why: consentWhy,
	}
}

// userKeySet names the user. key a `magus config set` on the line sets, "" for none. An
// argument it cannot read counts, since it may name one.
func userKeySet(line string, d Dialect) string {
	cmds, _ := ParseCommandsDialect(line, d)
	for _, c := range cmds {
		if path.Base(c.Name) != hint.DefaultBinaryName {
			continue
		}
		if words := magusSubcommandWords(c.Args); len(words) < 2 || words[0] != "config" || words[1] != "set" {
			continue
		}
		for _, a := range c.Args {
			if strings.HasPrefix(a, "-") || !strings.Contains(a, "=") {
				continue
			}
			key, _, err := config.ParseSetArg(a)
			switch {
			case err != nil:
				return "a key magus cannot read"
			case key == "user" || strings.HasPrefix(key, "user."):
				return key
			}
		}
	}
	return ""
}

// transfer is one cp, mv, install, ln or rsync on a line, its paths placed.
type transfer struct {
	sources []string
	// dest is "" for an ln of one operand, which links into where it runs.
	dest  string
	links bool
}

// transfers are the line's calls that put one path at another, leaving out a path only
// running the line reveals.
func transfers(line string, d Dialect, start, home string) []transfer {
	var out []transfer
	table := newScriptDirs(start, home)
	eachScript(line, d, func(sf *scriptFile) bool {
		dirs := table.of(sf)
		syntax.Walk(sf.file, func(n syntax.Node) bool {
			stmt, ok := n.(*syntax.Stmt)
			if !ok {
				return true
			}
			for _, c := range shellCommands(sf.text, stmt, d, placeableWord) {
				name := path.Base(c.Name)
				if !slices.Contains([]string{"cp", "mv", "install", "ln", "rsync"}, name) {
					continue
				}
				paths, dest := transferPaths(name, c.Args)
				t := transfer{links: name == "ln"}
				if at, placed := (placedWord{dest, dirs[stmt]}).place(home); placed {
					t.dest = at
				}
				for _, p := range paths {
					if at, placed := (placedWord{p, dirs[stmt]}).place(home); placed {
						t.sources = append(t.sources, at)
					}
				}
				out = append(out, t)
			}
			return true
		})
		return true
	})
	return out
}

// targetDirectoryFlag matches -t, on its own or ending a cluster of short flags.
var targetDirectoryFlag = regexp.MustCompile(`^-[A-Za-z]*t$`)

// transferPaths splits a transfer's operands into its sources and its destination, the one
// -t names included.
func transferPaths(name string, args []string) (sources []string, dest string) {
	takesValue, intoDir := "mogSt", targetDirectoryFlag
	if name == "rsync" {
		// Its -m, -o, -g, -S and -t take no value.
		takesValue, intoDir = "", nil
	}
	sources = operands(args, takesValue)
	for i, a := range args {
		if intoDir != nil && intoDir.MatchString(a) && i+1 < len(args) {
			return sources, args[i+1]
		}
		if to, ok := strings.CutPrefix(a, "--target-directory="); ok {
			return sources, to
		}
	}
	if len(sources) < 2 {
		return sources, ""
	}
	return sources[:len(sources)-1], sources[len(sources)-1]
}
