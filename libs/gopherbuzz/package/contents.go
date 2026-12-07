package pack

import (
	"errors"
	"fmt"
	"image/png"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/ast"
	"github.com/egladman/magus/libs/gopherbuzz/package/host"
)

// StageDir is where Build writes the generated host, under the manifest's
// directory and then the executable's name.
const StageDir = "gen/buzzpack"

// minIconSide is the smallest icon accepted, in pixels. The largest slot of
// an icns is twice it.
const minIconSide = 512

// contents is what an App's paths hold on disk.
type contents struct {
	// moduleRoot is the directory of the go.mod the host is built in.
	moduleRoot string
	stage      string
	// sources maps an import path to its file.
	sources map[string]string
	// assets maps an embedded path to its file.
	assets map[string]string
	icon   string
}

// Check reports every Refusal a build on goos would: Validate's, then those
// found by reading the files the App names. It writes nothing.
func Check(app *App, goos string) error {
	_, err := app.check(goos)
	return err
}

func (a *App) check(goos string) (*contents, error) {
	if err := a.Validate(goos); err != nil {
		return nil, err
	}
	if a.Dir == "" {
		return nil, Refusal{Field: "dir", Reason: "the App has no directory to resolve its paths against"}
	}
	c := &contents{
		stage:   filepath.Join(a.Dir, filepath.FromSlash(StageDir), a.Executable),
		sources: map[string]string{},
		assets:  map[string]string{},
		icon:    filepath.Join(a.Dir, filepath.FromSlash(a.Icon)),
	}
	var r refusals
	c.moduleRoot = moduleRoot(a.Dir)
	if c.moduleRoot == "" {
		r.add("dir", "no go.mod at or above %s; the host is built inside the application's Go module", a.Dir)
	}
	for i, tree := range a.Sources {
		a.collectSources(&r, c, fmt.Sprintf("sources[%d]", i), tree)
	}
	for i, tree := range a.Assets {
		a.collectAssets(&r, c, fmt.Sprintf("assets[%d]", i), tree)
	}
	if len(r) == 0 {
		a.checkEntry(&r, c)
	}
	checkIcon(&r, c.icon)
	if err := r.err(); err != nil {
		return nil, err
	}
	return c, nil
}

// moduleRoot is the nearest directory at or above dir that holds a go.mod, or
// "".
func moduleRoot(dir string) string {
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// walkTree calls visit with each regular file under tree.Dir and its
// slash-separated path below it. It refuses a tree overlapping the stage, and
// a symlink or other special file. It reports whether the tree was read.
func (a *App) walkTree(r *refusals, field string, tree Tree, visit func(file, rel string)) bool {
	root := filepath.Join(a.Dir, filepath.FromSlash(tree.Dir))
	stageRoot := filepath.Join(a.Dir, filepath.FromSlash(StageDir))
	if within(stageRoot, root) || within(root, stageRoot) {
		r.add(field+".dir", "%q overlaps %s, where buzzpack writes the host; name a directory beside it", tree.Dir, StageDir)
		return false
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		r.add(field+".dir", "%q is not a directory", tree.Dir)
		return false
	}
	err = filepath.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			r.add(field, "%s is not a regular file", path.Join(tree.Dir, filepath.ToSlash(rel)))
			return nil
		}
		visit(file, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		r.add(field+".dir", "%q: %v", tree.Dir, err)
		return false
	}
	return true
}

// within reports whether dir is parent or lies under it.
func within(parent, dir string) bool {
	rel, err := filepath.Rel(parent, dir)
	return err == nil && filepath.IsLocal(rel)
}

func (a *App) collectSources(r *refusals, c *contents, field string, tree Tree) {
	found := 0
	walked := a.walkTree(r, field, tree, func(file, rel string) {
		if !strings.HasSuffix(rel, host.SourceExt) {
			return
		}
		found++
		shown := path.Join(tree.Dir, rel)
		importPath := path.Join(tree.Prefix, strings.TrimSuffix(rel, host.SourceExt))
		if !importPathPattern.MatchString(importPath) {
			r.add(shown, "its import path %q is not made of identifiers; rename the file", importPath)
			return
		}
		if prev, ok := c.sources[importPath]; ok {
			r.add(shown, "import path %q is already %s; give one tree a prefix", importPath, a.shown(prev))
			return
		}
		src, err := os.ReadFile(file)
		if err != nil {
			r.add(shown, "%v", err)
			return
		}
		if _, err := buzz.Parse(string(src)); err != nil {
			r.add(shown, "does not parse: %v", err)
			return
		}
		c.sources[importPath] = file
	})
	if walked && found == 0 {
		r.add(field+".dir", "%q holds no %s file", tree.Dir, host.SourceExt)
	}
}

func (a *App) collectAssets(r *refusals, c *contents, field string, tree Tree) {
	a.walkTree(r, field, tree, func(file, rel string) {
		embedded := path.Join(tree.Prefix, rel)
		if prev, ok := c.assets[embedded]; ok {
			r.add(path.Join(tree.Dir, rel), "asset path %q is already %s; give one tree a prefix", embedded, a.shown(prev))
			return
		}
		c.assets[embedded] = file
	})
}

// shown is file as the manifest would spell it.
func (a *App) shown(file string) string {
	rel, err := filepath.Rel(a.Dir, file)
	if err != nil {
		return file
	}
	return filepath.ToSlash(rel)
}

// checkEntry refuses an entry no source provides, and one with no main: a
// strict Buzz module runs nothing at its top level.
func (a *App) checkEntry(r *refusals, c *contents) {
	file, ok := c.sources[a.Entry]
	if !ok {
		r.add("entry", "no source has the import path %q", a.Entry)
		return
	}
	src, err := os.ReadFile(file)
	if err != nil {
		r.add("entry", "%v", err)
		return
	}
	prog, err := buzz.Parse(string(src))
	if err != nil {
		r.add("entry", "%v", err)
		return
	}
	for _, stmt := range prog.Stmts {
		if fn, ok := stmt.(*ast.FunDecl); ok && fn.Name == "main" && !fn.IsExtern {
			return
		}
	}
	r.add("entry", "%s declares no fun main(args: [str])", a.shown(file))
}

func checkIcon(r *refusals, file string) {
	f, err := os.Open(file)
	if err != nil {
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err
		}
		r.add("icon", "%v", err)
		return
	}
	defer func() { _ = f.Close() }()
	cfg, err := png.DecodeConfig(f)
	if err != nil {
		r.add("icon", "is not a PNG: %v", err)
		return
	}
	if cfg.Width != cfg.Height {
		r.add("icon", "is %dx%d; an icon is square", cfg.Width, cfg.Height)
		return
	}
	if cfg.Width < minIconSide {
		r.add("icon", "is %d pixels a side; it needs at least %d", cfg.Width, minIconSide)
	}
}
