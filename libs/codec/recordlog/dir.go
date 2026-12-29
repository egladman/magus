package recordlog

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// Prefix describes the records kept under one name. Name and Holds are required.
type Prefix struct {
	// Name is where the stores are, such as "deploys/history". It covers the store with that
	// name and every store below it.
	//
	// It is lowercase segments joined by slashes, with no file extension. No segment repeats a
	// word of its parent.
	Name string
	// Holds is what each record is, such as "deploy". It is written in the file, and a file
	// that holds something else fails with [ErrWrongFile].
	Holds string
	// Perm is the mode of a new store file. Zero means 0600, so only its owner can read or
	// write it. An existing file keeps its mode. A new directory is searchable by whoever may
	// read the file.
	Perm fs.FileMode
	// NoSync skips the disk flush on each save. Saves are faster and survive the program
	// crashing, but a power cut may lose or damage recent ones.
	NoSync bool
}

// Dir describes a directory of stores. Goroutines may share one.
type Dir struct {
	root   string
	logger *slog.Logger
	// prefixes has the longest name first, so the first that covers a store is the closest.
	prefixes []Prefix

	mu     sync.Mutex
	anchor directory
}

// OpenDir describes the stores under root. The first save creates missing directories.
// Once seen, a directory that disappears or is replaced stops a save.
//
// The required logger reports problems that did not stop a save.
//
// The longest prefix that covers a store applies, and takes nothing from a shorter one. The
// error names every prefix at fault.
func OpenDir(root string, logger *slog.Logger, prefixes ...Prefix) (*Dir, error) {
	if root == "" {
		return nil, errors.New("open directory: empty path")
	}
	if logger == nil {
		return nil, fmt.Errorf("open directory %s: needs a logger", root)
	}
	if err := checkPrefixes(prefixes); err != nil {
		return nil, fmt.Errorf("open directory %s: %w", root, err)
	}
	abs, err := filepath.Abs(root)
	if err == nil {
		abs, err = followLinks(abs)
	}
	if err != nil {
		return nil, fmt.Errorf("open directory %s: %w", root, err)
	}
	anchor, err := existingDir(abs)
	if err != nil {
		return nil, fmt.Errorf("open directory %s: %w", root, err)
	}
	d := &Dir{root: abs, logger: logger, prefixes: slices.Clone(prefixes), anchor: anchor}
	for i := range d.prefixes {
		d.prefixes[i].Perm = cmp.Or(d.prefixes[i].Perm, 0o600)
	}
	slices.SortStableFunc(d.prefixes, func(a, b Prefix) int { return cmp.Compare(len(b.Name), len(a.Name)) })
	return d, nil
}

// directory remembers the identity of an existing directory. A mount point
// may still exist after the drive holding the store has disappeared.
type directory struct {
	path string
	info fs.FileInfo
}

func existingDir(path string) (directory, error) {
	for {
		info, err := os.Stat(path)
		if err == nil {
			return directory{path: path, info: info}, nil
		}
		parent := filepath.Dir(path)
		if !errors.Is(err, fs.ErrNotExist) || parent == path {
			return directory{}, err
		}
		path = parent
	}
}

func (d directory) check() error {
	info, err := os.Stat(d.path)
	if err != nil {
		return err
	}
	if !os.SameFile(info, d.info) {
		return fmt.Errorf("directory %s was replaced: %w", d.path, fs.ErrNotExist)
	}
	return nil
}

// checkRoot remembers the root as soon as it exists, including when a
// different store created it.
func (d *Dir) checkRoot() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.anchor.check(); err != nil {
		return err
	}
	if d.anchor.path == d.root {
		return nil
	}
	current, err := existingDir(d.root)
	if err != nil {
		return err
	}
	d.anchor = current
	return nil
}

func checkPrefixes(prefixes []Prefix) error {
	if len(prefixes) == 0 {
		return errors.New("declares no prefix, so no store could open")
	}
	var errs []error
	seen := map[string]bool{}
	for _, p := range prefixes {
		_, err := parseName(p.Name)
		errs = append(errs, err, checkRepeats(p.Name))
		if seen[p.Name] {
			errs = append(errs, fmt.Errorf("%w: %q is declared twice", ErrInvalidName, p.Name))
		}
		seen[p.Name] = true
		if p.Holds == "" {
			errs = append(errs, fmt.Errorf("prefix %q needs Holds, to say what its records are", p.Name))
		}
		if p.Perm&^fs.ModePerm != 0 {
			errs = append(errs, fmt.Errorf("prefix %q has mode %v, and only permission bits are allowed", p.Name, p.Perm))
		}
	}
	return errors.Join(errs...)
}

// storeName is a store's name once parseName has checked it.
type storeName string

// parseName allows only bytes that name one file on every system. A dot could name a store's
// own lock file, and capitals name the same file twice where case is ignored.
func parseName(name string) (storeName, error) {
	for segment := range strings.SplitSeq(name, "/") {
		if segment == "" {
			return "", fmt.Errorf("%w: %q has an empty segment", ErrInvalidName, name)
		}
		for _, r := range segment {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_' {
				return "", fmt.Errorf("%w: %q holds %q, and a segment is lowercase letters, digits, '-' and '_'",
					ErrInvalidName, name, string(r))
			}
		}
	}
	if !filepath.IsLocal(filepath.FromSlash(name)) {
		return "", fmt.Errorf("%w: %q is not a file name on this system", ErrInvalidName, name)
	}
	return storeName(name), nil
}

// isBelow reports whether n is in the directory called parent.
func (n storeName) isBelow(parent string) bool { return strings.HasPrefix(string(n), parent+"/") }

// checkRepeats refuses "deploys/deploy-history", which says no more than "deploys/history".
func checkRepeats(name string) error {
	segments := strings.Split(name, "/")
	for i := 1; i < len(segments); i++ {
		parent := singulars(segments[i-1])
		for _, w := range singulars(segments[i]) {
			if slices.Contains(parent, w) {
				return fmt.Errorf("%w: in %q, %q repeats its parent %q", ErrInvalidName, name, segments[i], segments[i-1])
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

// prefix finds the prefix that covers the store called name.
func (d *Dir) prefix(name storeName) (Prefix, error) {
	for _, p := range d.prefixes {
		if storeName(p.Name).isBelow(string(name)) {
			return Prefix{}, fmt.Errorf("%w: %q is the directory of the declared prefix %q", ErrInvalidName, name, p.Name)
		}
	}
	for _, p := range d.prefixes {
		if p.Name == string(name) || name.isBelow(p.Name) {
			return p, nil
		}
	}
	return Prefix{}, d.undeclaredError(name)
}

// undeclaredError names the prefix that the fewest edits turn the start of name into.
func (d *Dir) undeclaredError(name storeName) error {
	segments := strings.Split(string(name), "/")
	cost := func(p Prefix) int {
		n := min(strings.Count(p.Name, "/")+1, len(segments))
		return edits(strings.Join(segments[:n], "/"), p.Name)
	}
	closest := slices.MinFunc(d.prefixes, func(a, b Prefix) int { return cmp.Compare(cost(a), cost(b)) })
	return fmt.Errorf("%w: %q is under no declared prefix, the closest is %q", ErrInvalidName, name, closest.Name)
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

// resolve is the path of the store called name with its links followed, so a rewrite replaces
// the file and not a link to it. [os.Root] refuses a link that leaves root, a dangling one
// included.
func (d *Dir) resolve(name storeName) (string, error) {
	local := filepath.FromSlash(string(name))
	path := filepath.Join(d.root, local)
	linked, err := d.hasLink(local)
	if err != nil || !linked {
		return path, err
	}
	root, err := os.OpenRoot(d.root)
	if err != nil {
		return "", err
	}
	for _, each := range []string{local, local + lockSuffix} {
		if _, err := root.Stat(each); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", errors.Join(fmt.Errorf("%w: it leads outside the directory: %w", ErrInvalidName, err), root.Close())
		}
	}
	if err := root.Close(); err != nil {
		return "", err
	}
	return followLinks(path)
}

// hasLink reports whether any part of the path local below root, or its lock file, is a link.
// Asking first keeps [os.OpenRoot] out of the usual open.
func (d *Dir) hasLink(local string) (bool, error) {
	parts := []string{local + lockSuffix}
	for p := local; p != "."; p = filepath.Dir(p) {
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
