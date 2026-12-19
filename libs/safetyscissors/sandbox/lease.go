package sandbox

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/egladman/magus/libs/safetyscissors/job"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
)

// Boundary is a job lease's write boundary over one checkout, derived from the lease's
// row by LeaseBoundary. The zero Boundary narrows nothing.
type Boundary struct {
	id       string
	from     job.LeaseSource
	root     string   // the checkout, resolved
	writable []string // granted write whatever the row says, resolved
	granted  []string // the row's write and remove paths, resolved
	row      job.Job  // read by HeldForRemoval
}

// LeaseBoundary derives the write boundary row declares over the checkout at root. It
// reports false when the row narrows nothing: it is not live, owns the whole checkout
// as a root lease, or is writable with no write paths. A read-only row grants no write
// there. writable paths get write whatever the row says (caches, temp dirs).
func LeaseBoundary(row job.Job, from job.LeaseSource, root string, writable ...string) (Boundary, bool) {
	if !narrows(row) {
		return Boundary{}, false
	}
	b := Boundary{id: row.ID, from: from, root: filesystem.ResolveRulePath(root), row: row}
	for _, w := range writable {
		if w != "" {
			b.writable = append(b.writable, filesystem.ResolveRulePath(w))
		}
	}
	if !row.ReadOnly {
		// The kernel cannot tell a removal from an edit, so a remove entry is granted
		// write; HeldForRemoval is how a writer refuses the edit.
		b.granted = grantedPaths(root, slices.Concat(row.Paths.Write, row.Paths.Remove), row.Paths.Deny)
	}
	return b, true
}

func (b Boundary) Lease() (string, job.LeaseSource) { return b.id, b.from }

// HeldForRemoval is the row's Remove entry covering the absolute path abs, if one does.
// Its holder may remove what is there or move it out, and edits nothing there.
func (b Boundary) HeldForRemoval(abs string) (string, bool) {
	abs = filesystem.ResolveRulePath(abs)
	if !filesystem.Under(abs, b.root) || abs == b.root {
		return "", false
	}
	rel, err := filepath.Rel(b.root, abs)
	if err != nil {
		return "", false
	}
	return b.row.HeldForRemoval(filepath.ToSlash(rel))
}

// Granted reports how many write grants the row's write paths resolved to.
func (b Boundary) Granted() int { return len(b.granted) }

// Narrow returns rules with every write grant on the checkout, or on a directory
// holding it, dropped, and the boundary's own write grants appended. Grants outside
// the checkout keep their writes. A deny path inside a write path costs the directory
// holding it (see splitAroundDenied).
func (b Boundary) Narrow(rules []filesystem.Rule) []filesystem.Rule {
	out := make([]filesystem.Rule, 0, len(rules)+len(b.granted)+len(b.writable))
	for _, r := range rules {
		if filesystem.Under(r.Path, b.root) || filesystem.Under(b.root, r.Path) {
			r.Write = false
		}
		out = append(out, r)
	}
	for _, p := range slices.Concat(b.granted, b.writable) {
		out = append(out, filesystem.Rule{Path: p, Read: true, Write: true})
	}
	return out
}

// Apply returns a copy of p narrowed to b and naming b's lease. A nil p stays nil.
func (b Boundary) Apply(p *Policy) *Policy {
	if p == nil {
		return nil
	}
	q := *p
	q.rules = filesystem.Ruleset{Rules: b.Narrow(p.rules.Rules)}
	q.lease, q.leaseFrom = b.id, b.from
	return &q
}

// narrows reports whether row states a boundary narrower than the checkout. Liveness
// is job.State.Live, as in the guard, so a row the guard ignores the sandbox ignores.
func narrows(row job.Job) bool {
	switch {
	case !row.State.Live():
		return false
	case row.ReadOnly:
		return true
	}
	return row.Parent != "" && len(row.Paths.Write)+len(row.Paths.Remove) > 0
}

// grantedPaths resolves write globs against root into paths to grant. A glob that
// matches nothing grants nothing, so a typo cannot grant a subtree. A literal path
// grants itself, or its parent when it is not created yet.
func grantedPaths(root string, write, deny []string) []string {
	denyAbs := make([]string, 0, len(deny))
	for _, f := range deny {
		denyAbs = append(denyAbs, filesystem.ResolveRulePath(filepath.Join(root, filepath.FromSlash(path.Clean(f)))))
	}

	// Containment is checked after resolving symlinks, or a link out of the checkout
	// would grant its target. The root itself is never a grant.
	rootAbs := filesystem.ResolveRulePath(root)
	matched := make([]string, 0, len(write))
	grant := func(abs string) {
		abs = filesystem.ResolveRulePath(abs)
		if abs == rootAbs || !filesystem.Under(abs, rootAbs) {
			return
		}
		matched = append(matched, splitAroundDenied(abs, denyAbs)...)
	}
	rootFS := os.DirFS(root)
	for _, g := range write {
		pattern := strings.TrimPrefix(path.Clean(filepath.ToSlash(g)), "/")
		if !strings.ContainsAny(pattern, "*?[{") {
			if abs := existingOrParent(root, filepath.Join(root, filepath.FromSlash(pattern))); abs != "" {
				grant(abs)
			}
			continue
		}
		hits, err := doublestar.Glob(rootFS, pattern)
		if err != nil {
			continue
		}
		for _, h := range hits {
			grant(filepath.Join(root, filepath.FromSlash(h)))
		}
	}

	slices.Sort(matched)
	matched = slices.Compact(matched)
	out := make([]string, 0, len(matched))
	for _, m := range matched {
		if len(out) > 0 && filesystem.Under(m, out[len(out)-1]) {
			continue
		}
		out = append(out, m)
	}
	return out
}

// existingOrParent reports abs when it exists, else its parent when that exists, else
// "". A path outside root is "".
func existingOrParent(root, abs string) string {
	if !filesystem.Under(abs, root) {
		return ""
	}
	for _, p := range []string{abs, filepath.Dir(abs)} {
		if _, err := os.Lstat(p); err == nil {
			return p
		}
	}
	return ""
}

// splitAroundDenied returns what may be granted for abs. That is abs itself if no
// denied path lies inside it, nothing if abs is inside one, else the same of each
// child. The directory holding a denied path is never granted.
func splitAroundDenied(abs string, deny []string) []string {
	holds := false
	for _, f := range deny {
		if filesystem.Under(abs, f) {
			return nil
		}
		holds = holds || filesystem.Under(f, abs)
	}
	if !holds {
		return []string{abs}
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		// A denied path lies inside abs, which cannot be enumerated: no safe subset.
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, splitAroundDenied(filepath.Join(abs, e.Name()), deny)...)
	}
	return out
}
