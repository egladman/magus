package file

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

var (
	// ErrUndeclared is a store name under no prefix its [Dir] declares.
	ErrUndeclared = errors.New("name is under no declared prefix")
	// ErrBadName is a prefix or store name a [Dir] does not accept.
	ErrBadName = errors.New("bad name")
	// ErrEscapes is a store name that a link leads out of its [Dir].
	ErrEscapes = errors.New("name leads outside the directory")
)

// Dir is a directory of stores and the prefixes that say where in it they go. It holds
// nothing open and never changes, so goroutines may share one.
type Dir struct {
	root     string
	prefixes []prefix
}

type prefix struct {
	name string
	opts options
}

// DirOption declares part of a [Dir].
type DirOption func(*Dir)

// Prefix declares that the store called name, and those below it, are kept with opts. The
// longest prefix that matches a store by whole segments wins.
//
// [WithHolds] is required. A prefix takes nothing from a shorter one: any other option left
// out has its default, the safe choice.
func Prefix(name string, opts ...Option) DirOption {
	return func(d *Dir) {
		o := options{perm: 0o600, log: slog.Default()}
		for _, opt := range opts {
			opt(&o)
		}
		d.prefixes = append(d.prefixes, prefix{name: name, opts: o})
	}
}

// OpenDir describes the stores under root. The first save creates root if it is missing.
//
// A prefix is lowercase segments joined by slashes, such as "deploys/history". It has no
// file extension, and no segment repeats a word of its parent. The error names every
// declaration at fault.
func OpenDir(root string, prefixes ...DirOption) (*Dir, error) {
	if root == "" {
		return nil, errors.New("open directory: empty path")
	}
	abs, err := filepath.Abs(root)
	if err == nil {
		abs, err = followLinks(abs)
	}
	if err != nil {
		return nil, fmt.Errorf("open directory %s: %w", root, err)
	}
	d := &Dir{root: abs}
	for _, declare := range prefixes {
		declare(d)
	}
	if err := d.check(); err != nil {
		return nil, fmt.Errorf("open directory %s: %w", root, err)
	}
	return d, nil
}

func (d *Dir) check() error {
	if len(d.prefixes) == 0 {
		return errors.New("declares no prefix, so no store could open")
	}
	var errs []error
	seen := map[string]bool{}
	for _, p := range d.prefixes {
		errs = append(errs, checkName(p.name), checkRepeats(p.name))
		if seen[p.name] {
			errs = append(errs, fmt.Errorf("%w: %q is declared twice", ErrBadName, p.name))
		}
		seen[p.name] = true
		if p.opts.holds == "" {
			errs = append(errs, fmt.Errorf("prefix %q needs WithHolds, to say what its records are", p.name))
		}
		if p.opts.log == nil || p.opts.perm == 0 || p.opts.perm&^fs.ModePerm != 0 {
			errs = append(errs, fmt.Errorf("prefix %q needs a logger and a nonzero permission mode, got %v", p.name, p.opts.perm))
		}
	}
	return errors.Join(errs...)
}

// checkName allows only bytes that name one file on every system. A dot could name a store's
// own lock file, and capitals name the same file twice where case is ignored.
func checkName(name string) error {
	for segment := range strings.SplitSeq(name, "/") {
		if segment == "" {
			return fmt.Errorf("%w: %q has an empty segment", ErrBadName, name)
		}
		for _, r := range segment {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_' {
				return fmt.Errorf("%w: %q holds %q, and a segment is lowercase letters, digits, '-' and '_'",
					ErrBadName, name, string(r))
			}
		}
	}
	if !filepath.IsLocal(filepath.FromSlash(name)) {
		return fmt.Errorf("%w: %q is not a file name on this system", ErrBadName, name)
	}
	return nil
}

// checkRepeats refuses "deploys/deploy-history", which says no more than "deploys/history".
func checkRepeats(name string) error {
	segments := strings.Split(name, "/")
	for i := 1; i < len(segments); i++ {
		parent := singulars(segments[i-1])
		for _, w := range singulars(segments[i]) {
			if slices.Contains(parent, w) {
				return fmt.Errorf("%w: in %q, %q repeats its parent %q", ErrBadName, name, segments[i], segments[i-1])
			}
		}
	}
	return nil
}

// singulars are a segment's words, each without a final s.
func singulars(segment string) []string {
	out := strings.FieldsFunc(segment, func(r rune) bool { return r == '-' || r == '_' })
	for i, w := range out {
		out[i] = strings.TrimSuffix(w, "s")
	}
	return out
}

// place finds the file and options of the store called name.
func (d *Dir) place(name string) (string, options, error) {
	if err := checkName(name); err != nil {
		return "", options{}, err
	}
	var best prefix
	for _, p := range d.prefixes {
		if below(p.name, name) {
			return "", options{}, fmt.Errorf("%w: %q is the directory of the declared prefix %q", ErrBadName, name, p.name)
		}
		if (name == p.name || below(name, p.name)) && len(p.name) > len(best.name) {
			best = p
		}
	}
	if best.name == "" {
		return "", options{}, fmt.Errorf("%w: %q, the closest is %q", ErrUndeclared, name, d.closest(name))
	}
	path, err := d.resolve(filepath.FromSlash(name))
	return path, best.opts, err
}

func below(name, parent string) bool { return strings.HasPrefix(name, parent+"/") }

// closest is the prefix the fewest edits turn the start of name into, the longer of two.
func (d *Dir) closest(name string) string {
	segments := strings.Split(name, "/")
	var best string
	fewest := -1
	for _, p := range d.prefixes {
		n := min(strings.Count(p.name, "/")+1, len(segments))
		cost := edits(strings.Join(segments[:n], "/"), p.name)
		if fewest < 0 || cost < fewest || (cost == fewest && len(p.name) > len(best)) {
			best, fewest = p.name, cost
		}
	}
	return best
}

// edits is the Levenshtein distance between a and b.
func edits(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range len(a) {
		diagonal := row[0]
		row[0] = i + 1
		for j := range len(b) {
			cost := diagonal
			if a[i] != b[j] {
				cost++
			}
			diagonal = row[j+1]
			row[j+1] = min(cost, diagonal+1, row[j]+1)
		}
	}
	return row[len(b)]
}

// resolve is the path of name with its links followed, so a rewrite replaces the file and not
// a link to it. [os.Root] refuses a link that leaves root, a dangling one included.
func (d *Dir) resolve(name string) (string, error) {
	path := filepath.Join(d.root, name)
	linked, err := d.hasLink(name)
	if err != nil || !linked {
		return path, err
	}
	root, err := os.OpenRoot(d.root)
	if errors.Is(err, fs.ErrNotExist) {
		return followLinks(path)
	}
	if err != nil {
		return "", err
	}
	for _, each := range []string{name, name + lockSuffix} {
		if _, err := root.Stat(each); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", errors.Join(fmt.Errorf("%w: %w", ErrEscapes, err), root.Close())
		}
	}
	if err := root.Close(); err != nil {
		return "", err
	}
	return followLinks(path)
}

// hasLink reports whether any part of name below root, or its lock file, is a link. Asking
// first keeps [os.OpenRoot] out of the usual open.
func (d *Dir) hasLink(name string) (bool, error) {
	parts := []string{name + lockSuffix}
	for p := name; p != "."; p = filepath.Dir(p) {
		parts = append(parts, p)
	}
	for _, p := range parts {
		info, err := os.Lstat(filepath.Join(d.root, p))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
		if err == nil && info.Mode()&fs.ModeSymlink != 0 {
			return true, nil
		}
	}
	return false, nil
}

// followLinks resolves the part of path that exists.
func followLinks(path string) (string, error) {
	target, err := filepath.EvalSymlinks(path)
	if !errors.Is(err, fs.ErrNotExist) || filepath.Dir(path) == path {
		return target, err
	}
	parent, err := followLinks(filepath.Dir(path))
	return filepath.Join(parent, filepath.Base(path)), err
}
