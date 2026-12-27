package vouch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"

	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/codec/json/lines"
	"github.com/egladman/magus/types"
)

// APIVersion stamps every line of the index.
const APIVersion types.APIVersion = "magus.known-binary/v1alpha1"

// fileName is one index per user, not per repository: a release has the same bytes in
// every repository, and `magus self update` runs outside any.
const fileName = "known-binaries.jsonl"

const (
	sourceRelease   = "release"
	sourceWorkspace = "workspace"
)

var (
	sha256Form  = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	releaseForm = regexp.MustCompile(`^release:([^:]+):([^/:]+/[^/:]+)$`)
)

// Entry is one vouched binary: the bytes hashing to Binary were built or installed from
// Inputs and put at Path. Inputs is the key, `release:<version>:<os>/<arch>` with Source
// "release", or `sha256:<64 hex>` with Source "workspace". Recorded is unix seconds.
// A line keeps the members this build does not declare.
type Entry struct {
	Inputs   string `json:"inputs"`
	Binary   string `json:"binary"`
	Path     string `json:"path"`
	Source   string `json:"source"`
	Recorded int64  `json:"recorded"`

	unknown map[string]json.RawMessage
}

type entryWire struct {
	APIVersion types.APIVersion `json:"api_version"`
	Inputs     string           `json:"inputs"`
	Binary     string           `json:"binary"`
	Path       string           `json:"path"`
	Source     string           `json:"source"`
	Recorded   int64            `json:"recorded"`
}

// MarshalJSON writes e as one index line, with the members it kept.
func (e Entry) MarshalJSON() ([]byte, error) {
	return json.MarshalWithUnknown(entryWire{
		APIVersion: APIVersion, Inputs: e.Inputs, Binary: e.Binary, Path: e.Path, Source: e.Source, Recorded: e.Recorded,
	}, e.unknown)
}

// UnmarshalJSON reads one index line, refusing another api_version and keeping the
// members it does not declare.
func (e *Entry) UnmarshalJSON(data []byte) error {
	var w entryWire
	unknown, err := json.UnmarshalWithUnknown(data, &w)
	if err != nil {
		return err
	}
	if w.APIVersion != APIVersion {
		return fmt.Errorf("vouch: an index line is %q, not %s", w.APIVersion, APIVersion)
	}
	*e = Entry{Inputs: w.Inputs, Binary: w.Binary, Path: w.Path, Source: w.Source, Recorded: w.Recorded, unknown: unknown}
	return nil
}

func (e Entry) check() error {
	switch {
	case releaseForm.MatchString(e.Inputs):
		if _, err := releaseVersion(e.Inputs); err != nil {
			return err
		}
		if e.Source != sourceRelease {
			return fmt.Errorf("vouch: inputs %q name a release, so the source is %q, not %q", e.Inputs, sourceRelease, e.Source)
		}
	case sha256Form.MatchString(e.Inputs):
		if e.Source != sourceWorkspace {
			return fmt.Errorf("vouch: inputs %q are a workspace digest, so the source is %q, not %q", e.Inputs, sourceWorkspace, e.Source)
		}
	default:
		return fmt.Errorf("vouch: inputs %q are neither `release:<version>:<os>/<arch>` nor `sha256:<64 hex>`", e.Inputs)
	}
	if !sha256Form.MatchString(e.Binary) {
		return fmt.Errorf("vouch: binary %q is not `sha256:<64 hex>`", e.Binary)
	}
	if !filepath.IsAbs(e.Path) {
		return fmt.Errorf("vouch: path %q is not absolute", e.Path)
	}
	return nil
}

// Index is the vouched binaries of one user. Its methods are safe for concurrent use,
// across processes too: a write holds the file's lock.
type Index struct {
	store file.JSONL[Entry]
}

// Open is the index under stateBase, the user state directory. It refuses an empty
// stateBase, and creates nothing until the first [Index.Record].
func Open(stateBase string) (*Index, error) {
	if stateBase == "" {
		return nil, errors.New("vouch: no user state directory to keep the index in")
	}
	store, err := file.NewJSONL(lines.Config[Entry]{
		Log:  slog.With(attr.Component("magus")),
		Path: filepath.Join(stateBase, "magus", fileName),
		Perm: 0o644,
		Key:  func(e Entry) string { return e.Inputs },
	})
	if err != nil {
		return nil, err
	}
	return &Index{store: store}, nil
}

// Find is the entry for inputs, the last line for that key. ok is false when none is
// recorded. An index that cannot be read is an error, never an empty answer.
func (x *Index) Find(inputs string) (Entry, bool, error) {
	entries, err := x.store.Load()
	if err != nil {
		return Entry{}, false, err
	}
	e, ok := find(entries, inputs)
	return e, ok, nil
}

func find(entries []Entry, inputs string) (Entry, bool) {
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Inputs == inputs {
			return entries[i], true
		}
	}
	return Entry{}, false
}

// Releases are the release entries for platform, `<os>/<arch>`, whose version satisfies
// constraint, in index order. Every version satisfies an empty constraint. One that does
// not parse is an error.
func (x *Index) Releases(constraint, platform string) ([]Entry, error) {
	fits := func(*semver.Version) bool { return true }
	if constraint != "" {
		c, err := semver.NewConstraint(constraint)
		if err != nil {
			return nil, fmt.Errorf("vouch: required_version %q is not a semver constraint: %w", constraint, err)
		}
		fits = c.Check
	}
	entries, err := x.store.Load()
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, e := range entries {
		m := releaseForm.FindStringSubmatch(e.Inputs)
		if e.Source != sourceRelease || m == nil || m[2] != platform {
			continue
		}
		v, err := releaseVersion(e.Inputs)
		if err != nil {
			return nil, err
		}
		if fits(v) {
			out = append(out, e)
		}
	}
	return out, nil
}

func releaseVersion(inputs string) (*semver.Version, error) {
	m := releaseForm.FindStringSubmatch(inputs)
	if m == nil {
		return nil, fmt.Errorf("vouch: inputs %q do not name a release", inputs)
	}
	v, err := semver.NewVersion(strings.TrimPrefix(m[1], "v"))
	if err != nil {
		return nil, fmt.Errorf("vouch: inputs %q name the version %q, which is not semver: %w", inputs, m[1], err)
	}
	return v, nil
}

// Record adds e and returns the entry standing afterwards. A standing entry for e.Inputs
// wins while its Path hashes to its Binary; one whose file is gone or changed is
// replaced. The check holds the index's lock, so two writers of one key end with one
// entry. A zero Recorded is stamped with now.
func (x *Index) Record(ctx context.Context, e Entry) (standing Entry, err error) {
	if err := e.check(); err != nil {
		return Entry{}, err
	}
	if e.Recorded == 0 {
		e.Recorded = time.Now().Unix()
	}
	var unchecked error
	err = x.store.Update(ctx, func(entries []Entry) []Entry {
		if cur, ok := find(entries, e.Inputs); ok {
			digest, err := fileDigest(cur.Path)
			switch {
			case err == nil && digest == cur.Binary:
				standing = cur
				return nil
			case err != nil && !errors.Is(err, os.ErrNotExist):
				unchecked = err
				return nil
			}
		}
		standing = e
		return []Entry{e}
	})
	if err != nil {
		return Entry{}, err
	}
	if unchecked != nil {
		return Entry{}, fmt.Errorf("vouch: the entry standing for %s could not be checked: %w", e.Inputs, unchecked)
	}
	return standing, nil
}

// fileDigest copies jobs.BinaryDigest, which this package cannot import: jobs reads the
// index.
func fileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("vouch: hash %s: %w", path, err)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}
