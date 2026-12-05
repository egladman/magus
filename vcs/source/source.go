package source

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/egladman/magus/types"
	"github.com/egladman/magus/vcs"
)

// remote is the one remote the scratch repository configures.
const remote = "origin"

// head names the remote's default branch.
const head = "HEAD"

// IsCommitID reports whether ref is a full lowercase hex commit id. Such a ref is the
// hash of what it names, so a fetch of it is content-addressed: it yields the same
// files wherever it runs. Any other ref names what the remote serves today.
func IsCommitID(ref string) bool {
	if len(ref) != 40 && len(ref) != 64 {
		return false
	}
	for _, c := range ref {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Fetch leaves the tracked files of ref in dir, which must be absent or empty, and
// returns the commit. ref is a full commit id, "HEAD" or a full ref name; a tag is
// peeled.
//
// `git archive` writes the files, so no symbolic link or submodule's contents. Only
// anonymous https is spoken. A failed Fetch leaves dir empty.
func Fetch(ctx context.Context, rawURL, ref, dir string) (types.Commit, error) {
	return fetch(ctx, rawURL, ref, dir, []string{"https"})
}

// repository is what Fetch needs of a driver.
type repository interface {
	types.RevisionFetcher
	types.RevisionExporter
	FindCommit(ctx context.Context, dir, rev string) (types.Commit, error)
}

// fetch is Fetch over the transports given, so a test can name a local repository by a
// file URL.
func fetch(ctx context.Context, rawURL, ref, dir string, transports []string) (commit types.Commit, err error) {
	if err := checkURL(rawURL, transports); err != nil {
		return types.Commit{}, err
	}
	if err := checkRef(ref); err != nil {
		return types.Commit{}, err
	}
	existed, err := checkDestination(dir)
	if err != nil {
		return types.Commit{}, err
	}

	scratch, err := os.MkdirTemp("", "magus-source-")
	if err != nil {
		return types.Commit{}, fmt.Errorf("source: %w", err)
	}
	defer func() {
		if rmErr := os.RemoveAll(scratch); rmErr != nil {
			err = errors.Join(err, fmt.Errorf("source: removing the scratch repository: %w", rmErr))
		}
	}()
	if err := writeScratchRepository(scratch, scratchConfig(rawURL, len(ref) == 64 && IsCommitID(ref), transports)); err != nil {
		return types.Commit{}, err
	}

	enabled := true
	res, err := vcs.Resolve(ctx, scratch, "", types.VCSOptions{Name: "git", Enabled: &enabled})
	if err != nil {
		return types.Commit{}, fmt.Errorf("source: %w", err)
	}
	var repo repository = res.VCS
	if repo == nil {
		return types.Commit{}, errors.New("source: no git driver resolved for the scratch repository")
	}

	id, err := fetchRef(ctx, repo, scratch, ref)
	if err != nil {
		return types.Commit{}, fmt.Errorf("fetching %s from %s: %w", ref, rawURL, err)
	}
	commit, err = repo.FindCommit(ctx, scratch, id)
	if err != nil {
		return types.Commit{}, fmt.Errorf("source: reading commit %s: %w", id, err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return types.Commit{}, fmt.Errorf("source: %w", err)
	}
	if err := repo.ExportRevision(ctx, scratch, id, dir); err != nil {
		return types.Commit{}, errors.Join(fmt.Errorf("source: exporting %s: %w", id, err), emptyDestination(dir, existed))
	}
	return commit, nil
}

// fetchRef brings ref into the repository at dir and returns the commit id it names.
func fetchRef(ctx context.Context, repo repository, dir, ref string) (string, error) {
	if IsCommitID(ref) {
		return ref, repo.FetchCommit(ctx, dir, remote, ref)
	}
	return repo.FetchRef(ctx, dir, remote, ref)
}

// checkURL accepts a URL whose scheme is one of transports. It refuses a credential,
// and any character that would end the quoted config value the URL is written to.
func checkURL(raw string, transports []string) error {
	bad := func(why string) error { return fmt.Errorf("source: refusing URL %q: %s", raw, why) }
	if raw == "" {
		return errors.New("source: a URL is required")
	}
	if strings.ContainsFunc(raw, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || r == '"' || r == '\\'
	}) {
		return bad(`whitespace, control characters, '"' and '\' are not allowed`)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return bad(err.Error())
	}
	if !slices.Contains(transports, u.Scheme) {
		return bad(fmt.Sprintf("only %s is fetched", strings.Join(transports, " or ")))
	}
	if u.User != nil {
		return bad("a URL carries no credentials")
	}
	if u.Scheme == "https" && u.Host == "" {
		return bad("it names no host")
	}
	return nil
}

// checkRef refuses a short name such as "main" before the scratch repository exists.
// A branch and a tag can share one, and guessing between them would be silent. The
// driver checks a full ref name's characters.
func checkRef(ref string) error {
	if IsCommitID(ref) || ref == head || strings.HasPrefix(ref, "refs/") {
		return nil
	}
	if ref == "" {
		return errors.New("source: a ref is required")
	}
	return fmt.Errorf("source: refusing ref %q: name a full lowercase commit id, HEAD, or a full ref name such as refs/heads/%s or refs/tags/%s", ref, ref, ref)
}

// checkDestination reports whether dir already exists, and refuses one that is not an
// empty directory.
func checkDestination(dir string) (existed bool, err error) {
	if dir == "" {
		return false, errors.New("source: a destination directory is required")
	}
	entries, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("source: %w", err)
	case len(entries) > 0:
		return false, fmt.Errorf("source: refusing destination %s: it is not empty", dir)
	}
	return true, nil
}

// emptyDestination undoes a failed export: it removes dir when Fetch made it, and only
// its entries when the caller did.
func emptyDestination(dir string, existed bool) error {
	if !existed {
		return os.RemoveAll(dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		errs = append(errs, os.RemoveAll(filepath.Join(dir, e.Name())))
	}
	return errors.Join(errs...)
}

// writeScratchRepository lays out an empty git repository at dir by hand, because
// `git init` copies the box's template directory, hooks included.
func writeScratchRepository(dir, config string) error {
	gitDir := filepath.Join(dir, ".git")
	for _, d := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(gitDir, d), 0o755); err != nil {
			return fmt.Errorf("source: %w", err)
		}
	}
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		return fmt.Errorf("source: %w", err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "config"), []byte(config), 0o644); err != nil {
		return fmt.Errorf("source: %w", err)
	}
	return nil
}

// scratchConfig is the scratch repository's config. The driver's fetch takes no
// transport or credential setting, so each rule is a line here:
//
//	protocol.allow         only transports run: no ext::, file or ssh helper, even
//	                       when the box's url.*.insteadOf rewrites the URL
//	credential.helper      emptied with core.askPass: nothing prompts or opens a keychain
//	transfer.fsckObjects   a malformed object, or a tree naming .git, is refused
//	remote.origin.tagOpt   no tag is followed
//	submodule.recurse      with fetch.recurseSubmodules: no submodule is fetched
//
// sha256 is known only from a 64-character commit id.
func scratchConfig(rawURL string, sha256 bool, transports []string) string {
	var b strings.Builder
	b.WriteString("[core]\n\tbare = false\n\thooksPath = " + os.DevNull + "\n\taskPass =\n")
	if sha256 {
		b.WriteString("\trepositoryformatversion = 1\n[extensions]\n\tobjectFormat = sha256\n")
	} else {
		b.WriteString("\trepositoryformatversion = 0\n")
	}
	b.WriteString("[protocol]\n\tallow = never\n")
	for _, t := range transports {
		fmt.Fprintf(&b, "[protocol %q]\n\tallow = always\n", t)
	}
	fmt.Fprintf(&b, "[remote %q]\n\turl = \"%s\"\n\ttagOpt = --no-tags\n", remote, rawURL)
	b.WriteString("[credential]\n\thelper =\n")
	b.WriteString("[transfer]\n\tfsckObjects = true\n")
	b.WriteString("[fetch]\n\trecurseSubmodules = false\n")
	b.WriteString("[submodule]\n\trecurse = false\n")
	b.WriteString("[gc]\n\tauto = 0\n[maintenance]\n\tauto = false\n")
	return b.String()
}
