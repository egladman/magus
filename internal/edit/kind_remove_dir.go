package edit

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/egladman/magus/types"
)

// errDirNotEmpty marks a [Plan.Apply] error for a directory the plan
// removes that holds an entry the plan does not account for.
var errDirNotEmpty = errors.New("edit: directory not empty")

const (
	// shownEntries caps the remaining entries a refusal names.
	shownEntries = 5
	notEmptyFix  = "remove or move each entry in the same plan, then remove the directory; recursive removal is not built"
	missingFix   = "no such file or directory; pass allow_missing: true (allowMissing in Buzz) if an absent path is the goal"
)

// removedDir is a directory the plan removes, with the entries it held
// when planned: a name, and a trailing slash for a directory.
type removedDir struct {
	path    string
	entries []string
}

// removeAbsent holds c as applied when its caller allows a missing
// path, and refuses it with EditPathMissing otherwise.
func (x *expander) removeAbsent(c types.SpliceChange) {
	if c.AllowMissing {
		x.already(c)
		return
	}
	x.out.Refused = append(x.out.Refused, types.Refusal{Path: c.Path, Code: string(types.EditPathMissing), Reason: missingFix})
}

// removeOther plans the removal of a path that is not a regular file:
// a directory goes to [Resolve], which judges it against the planned
// tree. Anything else is refused with reason, why it is no file.
func (x *expander) removeOther(c types.SpliceChange, reason string) {
	root, err := os.OpenRoot(x.root)
	if err != nil {
		x.refuse(c, err.Error())
		return
	}
	defer root.Close()
	rel := filepath.FromSlash(c.Path)
	info, err := root.Lstat(rel)
	switch {
	case err == nil && info.IsDir():
		x.out.RemovesDirs = append(x.out.RemovesDirs, c.Path)
	case err == nil && info.Mode()&fs.ModeSymlink != 0:
		if target, err := root.Stat(rel); err == nil && target.IsDir() {
			x.refuse(c, "a symlink to a directory: removing it would remove the link, not the directory, so splice removes neither")
			return
		}
		x.refuse(c, reason)
	default:
		x.refuse(c, reason)
	}
}

// resolveDirs plans the removal of each directory in dirs. Every entry
// counts, untracked and ignored ones too: each is a file the plan
// removes or moves away, or a directory it removes by name.
func (p *Plan) resolveDirs(dirs []string) {
	if len(dirs) == 0 {
		return
	}
	root, err := os.OpenRoot(p.root)
	if err != nil {
		p.refuse(types.Refusal{Path: dirs[0], Reason: err.Error()})
		return
	}
	defer root.Close()
	named := map[string]bool{}
	for _, d := range dirs {
		rel, ok := localPath(d)
		switch {
		case !ok:
			p.refuse(types.Refusal{Path: d, Reason: notLocal})
		case rel == ".":
			p.refuse(types.Refusal{Path: d, Reason: "the workspace root is never removed"})
		case path.Base(rel) == ".git":
			p.refuse(types.Refusal{Path: rel, Reason: "a version control directory is never removed"})
		default:
			named[rel] = true
		}
	}
	gone := map[string]bool{}
	for _, f := range p.files {
		if f.removed {
			gone[f.path] = true
		}
	}
	for _, dir := range slices.Sorted(maps.Keys(named)) {
		entries, err := listDir(root, dir)
		if err != nil {
			p.refuse(types.Refusal{Path: dir, Reason: err.Error()})
			continue
		}
		var remain []string
		for _, e := range entries {
			name, isDir := strings.CutSuffix(e, "/")
			rel := path.Join(dir, name)
			if (isDir && !named[rel]) || (!isDir && !gone[rel]) {
				remain = append(remain, rel)
			}
		}
		for _, f := range p.files {
			if f.created && strings.HasPrefix(f.path, dir+"/") {
				remain = append(remain, f.path)
			}
		}
		if len(remain) > 0 {
			p.refuse(types.Refusal{Path: dir, Code: string(types.EditDirNotEmpty),
				Reason: fmt.Sprintf("holds %s once the plan is applied; %s", listed(remain), notEmptyFix)})
			continue
		}
		p.dirs = append(p.dirs, removedDir{path: dir, entries: entries})
	}
	slices.SortFunc(p.dirs, func(a, b removedDir) int {
		return cmp.Or(cmp.Compare(strings.Count(b.path, "/"), strings.Count(a.path, "/")), cmp.Compare(a.path, b.path))
	})
}

// listDir lists the directory rel under root, sorted, each
// directory marked with a trailing slash. A symlink is an entry and is
// never followed.
func listDir(root *os.Root, rel string) ([]string, error) {
	info, err := root.Lstat(filepath.FromSlash(rel))
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("not a directory (%s)", info.Mode().Type().String())
	}
	f, err := root.Open(filepath.FromSlash(rel))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	des, err := f.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(des))
	for _, de := range des {
		if de.IsDir() {
			names = append(names, de.Name()+"/")
		} else {
			names = append(names, de.Name())
		}
	}
	slices.Sort(names)
	return names, nil
}

// listed names up to shownEntries of paths and counts the rest.
func listed(paths []string) string {
	if len(paths) <= shownEntries {
		return strings.Join(paths, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(paths[:shownEntries], ", "), len(paths)-shownEntries)
}

// RemovesDirs are the workspace-relative directories the plan
// removes, deepest first, which is the order [Plan.Apply] removes
// them in. Empty for a refused plan.
func (p *Plan) RemovesDirs() []string {
	if len(p.refused) > 0 {
		return nil
	}
	out := make([]string, 0, len(p.dirs))
	for _, d := range p.dirs {
		out = append(out, d.path)
	}
	return out
}

// checkDirsUnchanged refuses a directory whose entries changed since
// Resolve. Apply calls it before publishing anything, because removing
// a directory only after its files are published would leave the tree
// half-edited.
func (p *Plan) checkDirsUnchanged(root *os.Root) error {
	for _, d := range p.dirs {
		now, err := listDir(root, d.path)
		if err != nil {
			return err
		}
		if !slices.Equal(now, d.entries) {
			p.refuse(types.Refusal{Path: d.path, Code: string(types.EditDirNotEmpty),
				Reason: fmt.Sprintf("its entries changed since the plan was made; %s", notEmptyFix)})
			return fmt.Errorf("%w: %s", errDirNotEmpty, d.path)
		}
	}
	return nil
}

// removeDirsPlanned removes each planned directory, deepest first,
// once every file is published.
func (p *Plan) removeDirsPlanned(root *os.Root) error {
	for _, d := range p.dirs {
		err := root.Remove(filepath.FromSlash(d.path))
		if errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST) {
			err = fmt.Errorf("%w: %w", errDirNotEmpty, err)
		}
		if err != nil {
			return fmt.Errorf("edit: every file written, remove directory %s: %w", d.path, err)
		}
	}
	return nil
}
