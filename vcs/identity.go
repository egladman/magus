package vcs

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// StateKeys returns the keys package state files a checkout's stores under: its repository identity and its checkout-path key.
func StateKeys(root string) (id, legacyID string) {
	return identity(root), pathIdentity(root)
}

// identity returns the stable identity of the repository behind root: its default
// remote, normalized so the ssh and https spellings of one repository agree.
//
// A checkout with no readable remote (no git, no config, no remote declared, or a
// remote too unusual to reduce with confidence) identifies as pathIdentity(root), so a
// repository that never grows a remote still keys a store of its own.
//
// Changing the remote re-keys the repository and orphans what was written under the old
// one. Adoption does NOT cover that: it carries forward the checkout-path key magus used
// before remotes did, and nothing records a previous remote to carry forward from. An
// org rename or a repository transfer therefore looks like a store that emptied itself.
// Closing that needs a recorded identity history, which is more machinery than the case
// has earned so far.
func identity(root string) string {
	// The guard resolves identity several times per command, so read config
	// without a subprocess. Falling back can separate clones, but guessing
	// at a remote could merge unrelated repositories.
	if u := ConfiguredRemote(root); u != "" {
		if id := remoteIdentity(u); id != "" {
			return id
		}
	}
	return pathIdentity(root)
}

// HasRemote reports whether name, an owner/name as a forge spells a repository, is one of
// the remotes of the checkout at root: any git remote, or another backend's default one.
// Case does not count, and neither does the host, which an ssh alias can respell.
func HasRemote(root, name string) bool {
	if !strings.Contains(name, "/") {
		return false
	}
	urls := []string{ConfiguredRemote(root)}
	for _, u := range gitConfigRemotes(gitCommonDir(root)) {
		urls = append(urls, u)
	}
	return slices.ContainsFunc(urls, func(u string) bool {
		_, path, _ := strings.Cut(remoteIdentity(u), "/")
		return strings.EqualFold(path, name)
	})
}

// pathIdentity returns the checkout-path identity that keyed the state stores before
// remotes did: a linked worktree resolves to its main checkout, anything else to root.
//
// It must keep producing byte-identical answers to the rule it replaced, including that
// rule's blind spot for a worktree of a bare repository. A "fix" here changes the key an
// existing store is filed under, which does not repair that store, it hides it.
func pathIdentity(root string) string {
	gitdir, ok := gitLinkedDir(root)
	if !ok {
		return root
	}
	if i := strings.Index(filepath.ToSlash(gitdir), "/.git/worktrees/"); i >= 0 {
		return filepath.Clean(gitdir[:i])
	}
	return filepath.Clean(gitdir)
}

// remoteIdentity reduces a remote URL to what two spellings of one repository share:
// host and path, without scheme, credentials, port, or the .git suffix.
//
// It returns "" for anything it cannot reduce with confidence, and the caller falls
// back to the checkout path. That direction is deliberate. A wrong reduction that
// happens to collide MERGES two repositories into one store, which is the failure this
// package cannot recover from; falling back merely splits them, which is the state
// before this package existed and is visible as a store that looks empty.
func remoteIdentity(u string) string {
	u = strings.TrimSpace(u)
	if u == "" {
		return ""
	}
	u = strings.TrimPrefix(u, "file://")
	// A filesystem remote has no host to fold. An ABSOLUTE one identifies as its
	// cleaned path; a relative one is refused, because "../shared.git" names a
	// different repository from every directory it is read in and would collide them
	// all onto one store.
	if strings.HasPrefix(u, ".") {
		return ""
	}
	if strings.HasPrefix(u, "/") || strings.HasPrefix(u, "~") {
		return filepath.Clean(strings.TrimSuffix(u, ".git"))
	}

	// One of the two network spellings, or nothing. Anything else reaching the host/path
	// split below would have a host invented for it: "C:/repos/r" on Windows reduces to
	// the host "c", which is a drive letter wearing a hostname.
	if _, rest, ok := strings.Cut(u, "://"); ok {
		u = rest
	} else if host, path, ok := strings.Cut(u, ":"); ok && scpLikeHost(host) {
		// scp-like: user@host:path/to/repo, where a colon does a slash's job.
		u = fmt.Sprintf("%s/%s", host, path)
	} else {
		return ""
	}
	// The LAST credential separator before the path. Cutting at the first leaves the
	// tail of a password containing "@" glued to the host, so one repository's ssh and
	// https spellings reduce to two identities.
	if i := strings.LastIndex(hostPart(u), "@"); i >= 0 {
		u = u[i+1:]
	}
	host, path, ok := strings.Cut(u, "/")
	if !ok {
		return ""
	}
	host = stripPort(host)
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if host == "" || path == "" {
		return ""
	}
	// The host folds and the path does not: DNS is case-insensitive, and a path is only
	// case-insensitive on some forges. Folding it would merge two repositories that
	// differ by case on a forge where that is a real distinction, and merging is the
	// one error with no recovery.
	return fmt.Sprintf("%s/%s", strings.ToLower(host), path)
}

// hostPart is everything before the first path separator, which is the only region a
// credential can appear in.
func hostPart(u string) string {
	if i := strings.IndexByte(u, '/'); i >= 0 {
		return u[:i]
	}
	return u
}

// scpLikeHost reports whether the text before a colon is a host rather than something
// else that colon-separates.
//
// Two things it must not mistake for one: a bracketed IPv6 literal, whose own colons
// come first, and a Windows drive letter, where "C:/repos/r" would otherwise reduce to
// the host "c".
func scpLikeHost(host string) bool {
	return len(host) > 1 && !strings.Contains(host, "/") && !strings.HasPrefix(host, "[")
}

// stripPort removes a trailing :port, leaving a bracketed IPv6 literal intact.
//
// Cutting at the first colon instead reduced every IPv6 remote to the host "[", so two
// unrelated repositories sharing a path on different hosts keyed ONE store. That is a
// collision rather than a split, and no reader would see it happen.
func stripPort(host string) string {
	if strings.HasPrefix(host, "[") {
		end := strings.Index(host, "]")
		if end < 0 {
			return ""
		}
		return host[:end+1]
	}
	if h, _, ok := strings.Cut(host, ":"); ok {
		return h
	}
	return host
}

// CheckoutRoot is the nearest ancestor of dir holding a .git entry: a directory
// in a main checkout, a file in a linked worktree. Empty when no ancestor is a
// checkout. It is how a path a host reported absolutely is reduced to the form
// every checkout of one repository shares, without magus knowing where any host
// keeps its worktrees.
func CheckoutRoot(dir string) string {
	for d := dir; d != "" && d != filepath.Dir(d); d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d
		}
	}
	return ""
}

// CheckoutRelative reduces an absolute file path to its slash-separated path inside
// the nearest checkout above it, the form every checkout of one repository shares and
// graph file nodes are keyed by. A relative path is returned as given; an absolute
// path with no checkout above it stays absolute, which a caller can read as "this
// checkout is gone".
func CheckoutRelative(p string) string {
	if !filepath.IsAbs(p) {
		return p
	}
	root := CheckoutRoot(filepath.Dir(p))
	if root == "" {
		return p
	}
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return p
	}
	return filepath.ToSlash(rel)
}
