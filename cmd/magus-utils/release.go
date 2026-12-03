package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/internal/selfupdate"
	"github.com/egladman/magus/libs/clikit/command"
	"github.com/egladman/magus/libs/clikit/exit"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/secrets"
	"github.com/egladman/magus/types"
	"golang.org/x/mod/semver"
	"gopkg.in/yaml.v3"
)

// ReleaseManifest is the machine-readable record for one shipped release.
// One file per version lives at releases/v<semver>.yaml in the repo root.
// Files are append-only and immutable once merged.
//
// Schema version 1 fields; additive changes only: do not remove or rename.
type ReleaseManifest struct {
	// Version is the semver tag, e.g. "v0.1.0".
	Version string `yaml:"version" json:"version"`
	// Date is the release date in YYYY-MM-DD form.
	Date string `yaml:"date" json:"date"`
	// Notes holds the Keep-a-Changelog sections as structured lists.
	Notes ReleaseNotes `yaml:"notes" json:"notes"`
	// Body is the trimmed markdown body of the release notes, used verbatim as
	// the Atom feed <summary>. Generated from Notes at cut time; for historical
	// releases, copied verbatim from CHANGELOG.md (trimmed, no leading newline).
	// XML-unsafe characters are escaped by the feed renderer, not here.
	Body string `yaml:"body" json:"body"`
	// Artifacts is the list of release assets with their verified checksums.
	// Sizes and SHA256 digests are populated by the release-cut tool at cut time.
	// Empty strings indicate the field was not available at migration time.
	Artifacts []ReleaseArtifact `yaml:"artifacts" json:"artifacts"`
	// Yanked, when true, marks a release that should not be used (security issue, etc.).
	Yanked bool `yaml:"yanked,omitempty" json:"yanked,omitempty"`
}

// ReleaseNotes holds the Keep-a-Changelog sections.
type ReleaseNotes struct {
	Added      []string `yaml:"added,omitempty"      json:"added,omitempty"`
	Changed    []string `yaml:"changed,omitempty"    json:"changed,omitempty"`
	Deprecated []string `yaml:"deprecated,omitempty" json:"deprecated,omitempty"`
	Removed    []string `yaml:"removed,omitempty"    json:"removed,omitempty"`
	Fixed      []string `yaml:"fixed,omitempty"      json:"fixed,omitempty"`
	Security   []string `yaml:"security,omitempty"   json:"security,omitempty"`
}

// changelogSections is Keep a Changelog 1.1.0's section set, in the order it lists them.
var changelogSections = []string{"Added", "Changed", "Deprecated", "Removed", "Fixed", "Security"}

// changelogEntryWordCap bounds one entry. An entry states the change and why a reader
// cares; the reasoning behind it belongs in the diff, the PR or an ADR.
const changelogEntryWordCap = 60

// breakingForm is false for a headline that starts with "Breaking" in any form but the two
// the changelog README allows, so a reader can match on the prefix.
func breakingForm(headline string) bool {
	if !strings.HasPrefix(strings.ToLower(headline), "breaking") {
		return true
	}
	return strings.HasPrefix(headline, "Breaking:") || strings.HasPrefix(headline, "Breaking for SDK callers:")
}

// lintUnreleased reports every way an Unreleased body departs from the changelog formula,
// one line per violation, empty when it conforms.
//
// The formula is Keep a Changelog plus this repo's entry shape: sections from
// changelogSections, in that order, each once; every entry a `- **headline**` sentence
// that ends in a period, continued on lines indented two spaces, within
// changelogEntryWordCap words. It is enforced rather than described because notesFromBodyString
// DROPS what it cannot place: an unknown heading or a stray line vanished from the
// release notes without a word.
func lintUnreleased(body string) []string {
	var problems []string
	last := -1
	inSection := false
	var entry strings.Builder
	entryLine := 0
	finish := func() {
		if entryLine == 0 {
			return
		}
		text := strings.TrimSpace(entry.String())
		if !strings.HasPrefix(text, "**") || strings.Count(text, "**") < 2 {
			problems = append(problems, fmt.Sprintf("line %d: an entry opens with a **bold headline**", entryLine))
		}
		if strings.HasPrefix(text, "**") && !breakingForm(text[2:]) {
			problems = append(problems, fmt.Sprintf("line %d: a headline that starts with Breaking opens with \"Breaking:\" or \"Breaking for SDK callers:\"", entryLine))
		}
		// A headline-only entry closes its sentence inside the bold.
		if !strings.HasSuffix(text, ".") && !strings.HasSuffix(text, ".**") {
			problems = append(problems, fmt.Sprintf("line %d: an entry ends with a period", entryLine))
		}
		if n := len(strings.Fields(text)); n > changelogEntryWordCap {
			problems = append(problems, fmt.Sprintf("line %d: entry is %d words; the cap is %d", entryLine, n, changelogEntryWordCap))
		}
		entry.Reset()
		entryLine = 0
	}
	for i, line := range strings.Split(body, "\n") {
		n := i + 1
		switch {
		case strings.TrimSpace(line) == "":
			finish()
		case strings.HasPrefix(line, "### "):
			finish()
			inSection = true
			name := strings.TrimSpace(line[4:])
			idx := slices.Index(changelogSections, name)
			switch {
			case idx < 0:
				problems = append(problems, fmt.Sprintf("line %d: %q is not a Keep a Changelog section (%s)", n, name, strings.Join(changelogSections, ", ")))
			case idx <= last:
				problems = append(problems, fmt.Sprintf("line %d: %q is out of order or repeated; the order is %s", n, name, strings.Join(changelogSections, ", ")))
			default:
				last = idx
			}
		case strings.HasPrefix(line, "- "):
			finish()
			if !inSection {
				problems = append(problems, fmt.Sprintf("line %d: an entry sits under a section heading", n))
			}
			entryLine = n
			entry.WriteString(strings.TrimPrefix(line, "- "))
		case strings.HasPrefix(line, "  ") && entryLine > 0:
			entry.WriteString(" " + strings.TrimSpace(line))
		default:
			finish()
			problems = append(problems, fmt.Sprintf("line %d: not a heading, an entry, or an entry's two-space continuation", n))
		}
	}
	finish()
	return problems
}

// ReleaseArtifact is one downloadable asset with its integrity data.
type ReleaseArtifact struct {
	Name     string `yaml:"name"     json:"name"`
	Platform string `yaml:"platform" json:"platform"`
	// Size is the byte count of the artifact as a decimal string, or "".
	Size string `yaml:"size" json:"size"`
	// SHA256 is the lowercase hex SHA-256 digest of the artifact, or "".
	SHA256 string `yaml:"sha256" json:"sha256"`
}

// releaseIndexAPIVersion is the constant of that name in internal/selfupdate, spelled again because this
// command does not import the client; a test pins the pair.
const releaseIndexAPIVersion = "magus.release-index/v1alpha1"

// ReleaseIndex is the machine-readable index served at public/release/index.json
// and read by `magus self update`. The URL and schema are frozen at birth;
// additive changes only.
type ReleaseIndex struct {
	APIVersion string `json:"api_version"`
	// compat(until: no supported release reads schema_version): the number a client through
	// v0.4.3 reads to accept the file.
	SchemaVersion int      `json:"schema_version"`
	KeyID         string   `json:"key_id"`
	Revoked       []string `json:"revoked,omitzero"`
	// ExpiresAt is how long a client may trust this file. It is the bound on replaying
	// an old index that names no revocation, so it is not optional; see ReleaseIndex in
	// internal/selfupdate for what it does and does not buy.
	ExpiresAt string         `json:"expires_at,omitzero"`
	Releases  []IndexRelease `json:"releases"`
	// Prereleases holds every manifest whose version is a prerelease, apart from
	// Releases, because a shipped client auto-selects the highest semver in Releases.
	// Nil rather than empty when there are none, so omitzero leaves the signed bytes
	// of an index without candidates as they were.
	Prereleases []IndexRelease `json:"prereleases,omitzero"`
}

// IndexValidity is how long a signed index is good for. Long, because nothing
// republishes it on a timer: a release does, and the Release index workflow does on
// demand. `magus doctor` warns as the deadline approaches, which is the part that
// makes the window survivable without a cron holding the signing key.
const IndexValidity = 180 * 24 * time.Hour

// IndexRelease is one release as the index publishes it: the version, and the
// artifacts a client can name and pin. The manifest's prose (date, notes, body)
// is deliberately absent. Nothing reads it here, it ships in the Atom feed and in
// the release YAML, and every byte of this file is covered by index.json.sig.
// omitzero, not omitempty: these bytes are signed, so they must not depend on how
// the binary that wrote them was built. Under GOEXPERIMENT=jsonv2, omitempty means
// "empty JSON value" and false is not one, so the same struct encodes to
// `"yanked":false` there and to nothing under v1, two different signatures for one
// release. omitzero means the zero value in both.
type IndexRelease struct {
	Version   string            `json:"version"`
	Yanked    bool              `json:"yanked,omitzero"`
	Artifacts []ReleaseArtifact `json:"artifacts"`
}

// buildIndex projects manifests (newest-first, as loadManifests returns them) onto the
// served schema. keyID and expiresAt are passed in rather than read from the ring and
// the clock here, so the transform stays a pure function of its inputs: the same
// arguments give byte-identical output, or nothing downstream can be compared. The
// order it preserves is loadManifests's, which is a total order over the manifest set.
func buildIndex(manifests []ReleaseManifest, keyID, expiresAt string, revoked []string) ReleaseIndex {
	idx := ReleaseIndex{
		APIVersion:    releaseIndexAPIVersion,
		SchemaVersion: 1,
		KeyID:         keyID,
		Revoked:       revoked,
		ExpiresAt:     expiresAt,
		Releases:      make([]IndexRelease, 0, len(manifests)),
	}
	for _, m := range manifests {
		artifacts := m.Artifacts
		if artifacts == nil {
			artifacts = []ReleaseArtifact{} // "artifacts":[] rather than null
		}
		rel := IndexRelease{
			Version:   m.Version,
			Yanked:    m.Yanked,
			Artifacts: artifacts,
		}
		if _, stable := types.ParseVersion(m.Version); !stable {
			idx.Prereleases = append(idx.Prereleases, rel)
			continue
		}
		idx.Releases = append(idx.Releases, rel)
	}
	return idx
}

// loadManifests reads all releases/*.yaml files from dir, sorted newest-first by
// semver. A parse failure, an unparsable version, and an empty result are all fatal:
// these bytes end up under a signature, and every caller publishes something a client
// reads, so "no releases" is a path mistake rather than a valid hollow answer.
func loadManifests(dir string) ([]ReleaseManifest, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dir, err)
	}

	var manifests []ReleaseManifest
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		var m ReleaseManifest
		if err := yaml.Unmarshal(data, &m); err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		if !semver.IsValid(m.Version) {
			return nil, fmt.Errorf("%s: version %q is not semver", path, m.Version)
		}
		manifests = append(manifests, m)
	}
	if len(manifests) == 0 {
		return nil, fmt.Errorf("no release manifests in %s (expected v<semver>.yaml files)", dir)
	}

	// Newest first, stable, with the version string as tiebreak: two versions
	// semver.Compare calls equal ("v1.0" and "v1.0.0") would otherwise order by
	// whichever one the sort happened to move, and these bytes are signed.
	//
	// semver.Compare rather than a hand-rolled parse: the one this replaced stopped at
	// the first non-digit, so v0.4.0-rc.1 and v0.4.0 compared equal.
	slices.SortStableFunc(manifests, func(a, b ReleaseManifest) int {
		if c := semver.Compare(b.Version, a.Version); c != 0 {
			return c
		}
		return strings.Compare(b.Version, a.Version)
	})
	return manifests, nil
}

// cutCommand folds the changelog fragments in unreleasedDir into a
// releases/v<version>.yaml manifest, alongside the size and SHA-256 of every
// artifact in artifactsDir, and deletes the fragments it folded: the manifest owns
// that text now, and the docs changelog page renders it from there.
//
// A prerelease records the same notes and deletes nothing.
// Its notes are a preview of the final release's, and the final cut has to fold every
// fragment again, since no later tool subtracts a candidate's notes from it.
//
// Usage: magus-utils cut -version v0.2.0 -artifacts ./dist -unreleased ./changes/unreleased -out ./releases
//
// The MAGUS_SIGNING_KEY env var is NOT required here; signing SHA256SUMS is a
// separate step (the release-sign target). The manifest itself is not signed; only
// index.json is signed (by releaseIndexCommand).
func cutCommand() command.Command {
	var version, artifactsDir, unreleasedDir, outDir string
	return command.Command{
		Name:  "cut",
		Short: "Fold the changelog fragments into a release manifest",
		Usage: "magus-utils cut -version v0.2.0 -artifacts ./dist -unreleased ./changes/unreleased -out ./releases",
		Flags: []command.Flag{
			{Name: "version", Kind: command.String, Doc: "the `version` to cut, such as v0.2.0", Target: &version},
			{Name: "artifacts", Kind: command.String, Doc: "the `dir` holding the release artifacts", Target: &artifactsDir},
			{Name: "unreleased", Kind: command.String, Doc: "the `dir` holding the changelog fragments", Target: &unreleasedDir},
			{Name: "out", Kind: command.String, Doc: "the `dir` the manifest is written to", Target: &outDir},
		},
		Run: func(context.Context, command.Invocation) error {
			if version == "" || artifactsDir == "" || unreleasedDir == "" || outDir == "" {
				return exit.Usagef("usage: magus-utils cut -version v0.2.0 -artifacts ./dist -unreleased ./changes/unreleased -out ./releases")
			}
			return cut(version, artifactsDir, unreleasedDir, outDir)
		},
	}
}

func cut(version, artifactsDir, unreleasedDir, outDir string) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", outDir, err)
	}
	outPath := filepath.Join(outDir, version+".yaml")
	if !semver.IsValid(version) {
		return fmt.Errorf("cut: -version %q is not a semantic version", version)
	}
	_, stable := types.ParseVersion(version)
	candidate := !stable

	artifacts, err := scanReleaseArtifacts(artifactsDir, version)
	if err != nil {
		return err
	}
	frags, err := readFragments(unreleasedDir)
	if err != nil {
		return fmt.Errorf("read fragments: %w", err)
	}

	// Ordering matters: the artifacts are hashed before the fragments are judged, so an
	// already-cut version is recognised without consuming anything. On a rerun the
	// fragments are gone (this call deleted them), and the check below would otherwise
	// fail first, reporting no notes when the work is simply already done.
	//
	// A rerun whose manifest names exactly these artifacts converges, because a publish
	// job can fail at any later step and must be resumable. DIFFERENT bytes under a
	// shipped tag stay a conflict.
	if cut, err := os.ReadFile(outPath); err == nil {
		var prev ReleaseManifest
		if err := yaml.Unmarshal(cut, &prev); err != nil {
			// Unreadable is not absent: convergence has to compare what is there, and a
			// file that will not parse is refused rather than overwritten.
			return fmt.Errorf("%s already exists but does not parse as a manifest, so this cut cannot "+
				"tell a rerun from a rebuild: %w", outPath, err)
		}
		if diff := artifactDiff(prev.Artifacts, artifacts); diff != "" {
			return fmt.Errorf("%s already exists and names different artifacts, release manifests are "+
				"immutable once committed, so this is a rebuild under a shipped tag rather than a rerun: %s",
				outPath, diff)
		}
		// A fragment the manifest already carries is one an interrupted cut folded but
		// did not delete.
		var folded []fragment
		for _, f := range frags {
			if !candidate && strings.Contains(prev.Body, f.entry) {
				folded = append(folded, f)
			}
		}
		if err := removeFragments(folded); err != nil {
			return err
		}
		fmt.Printf("%s already names these %d artifact(s); nothing to cut\n", outPath, len(artifacts))
		return nil
	}

	if len(frags) == 0 {
		return fmt.Errorf("%s holds no changelog fragments, and %s does not exist: "+
			"an earlier run consumed the fragments without leaving the manifest behind, recover them from that "+
			"run's checkout or from git history and cut again", unreleasedDir, outPath)
	}
	body := renderUnreleased(frags)
	m := ReleaseManifest{
		Version:   version,
		Date:      time.Now().UTC().Format("2006-01-02"),
		Notes:     notesFromBodyString(body),
		Body:      body,
		Artifacts: artifacts,
	}

	out, err := yaml.Marshal(m)
	if err != nil {
		return fmt.Errorf("marshal manifest: %w", err)
	}

	// The manifest lands before any fragment is deleted, so no failure destroys notes
	// a manifest never got, and a rerun finishes an interrupted deletion (above). The
	// fsync is what makes that ordering hold across a crash.
	if err := file.WriteFileAtomic(outPath, out, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", outPath, err)
	}
	if candidate {
		fmt.Printf("wrote %s from %d fragment(s); kept them for the final release, since %s is a prerelease\n",
			outPath, len(frags), version)
		return nil
	}
	fmt.Printf("wrote %s from %d fragment(s)\n", outPath, len(frags))
	return removeFragments(frags)
}

// removeFragments deletes folded fragments, reporting every failure.
func removeFragments(frags []fragment) error {
	var errs []error
	for _, f := range frags {
		if err := os.Remove(f.path); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("delete folded fragments, rerun cut to finish: %w", err)
	}
	return nil
}

// releaseIndexCommand builds index.json from releases/*.yaml and signs those exact
// bytes into index.json.sig. Both land in outDir, which is the tracked
// docs/gen/public/release/; the site render copies that directory out verbatim
// rather than regenerating it, so the signature covers the bytes a client
// downloads.
//
// Usage: magus-utils release-index -releases ./releases -out ./docs/gen/public/release [-expires <RFC3339>] [-no-sign]
//
// This tool, and not the docs render, emits the file BECAUSE of the signature.
// index.json is rendered on every main push and signed only on a tag, so a
// renderer that could write it would overwrite a signed file with an unsigned one
// the next time anything merged.
func releaseIndexCommand() command.Command {
	var releasesDir, outDir, expiresAt string
	var sign bool
	return command.Command{
		Name:  "release-index",
		Short: "Build and sign the release index",
		Usage: "magus-utils release-index -releases ./releases -out ./docs/gen/public/release [-expires <RFC3339>] [-no-sign]",
		Flags: []command.Flag{
			{Name: "releases", Kind: command.String, Doc: "the `dir` holding releases/*.yaml", Target: &releasesDir},
			{Name: "out", Kind: command.String, Doc: "the `dir` index.json and its signature are written to", Target: &outDir},
			{Name: "expires", Kind: command.String, Doc: "when the index expires, as an RFC3339 `time`", Target: &expiresAt},
			{Name: "sign", Kind: command.Bool, Default: true, Doc: "sign index.json into index.json.sig", Target: &sign},
		},
		Run: func(context.Context, command.Invocation) error {
			if releasesDir == "" || outDir == "" {
				return exit.Usagef("usage: magus-utils release-index -releases ./releases -out ./docs/gen/public/release [-expires <RFC3339>] [-no-sign]")
			}
			return releaseIndex(releasesDir, outDir, expiresAt, !sign)
		},
	}
}

func releaseIndex(releasesDir, outDir, expiresAt string, skipSign bool) error {
	manifests, err := loadManifests(releasesDir)
	if err != nil {
		return err
	}
	// The index names the key that will sign it, and lists the keys no client may
	// accept. Both come from the ring this binary embeds, so they cannot disagree with
	// what a magus built from the same commit trusts.
	active, err := selfupdate.ReleaseKeys().Active()
	if err != nil {
		return err
	}
	if expiresAt == "" {
		expiresAt = time.Now().UTC().Add(IndexValidity).Format(time.RFC3339)
	} else if _, err := time.Parse(time.RFC3339, expiresAt); err != nil {
		return fmt.Errorf("-expires %q is not RFC3339: %w", expiresAt, err)
	}
	data, err := json.Marshal(buildIndex(manifests, active.ID, expiresAt, selfupdate.ReleaseKeys().RevokedIDs()))
	if err != nil {
		return fmt.Errorf("marshal index: %w", err)
	}
	data = append(data, '\n')

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", outDir, err)
	}
	idxPath := filepath.Join(outDir, "index.json")
	if err := os.WriteFile(idxPath, data, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", idxPath, err)
	}
	fmt.Printf("wrote %s (%d releases, %d bytes)\n", idxPath, len(manifests), len(data))

	if skipSign {
		return nil
	}

	// An unset key is fatal rather than a warning. A release job that quietly skipped
	// the signature is how index.json.sig came to 404 for every user of v0.3.0; a
	// caller that genuinely wants the unsigned file asks for it with -no-sign.
	signingKey := secrets.New(os.Getenv("MAGUS_SIGNING_KEY"))
	if signingKey.IsZero() {
		return fmt.Errorf("MAGUS_SIGNING_KEY is not set, pass -no-sign to write index.json without a signature")
	}
	keyBytes, err := hex.DecodeString(signingKey.Reveal())
	if err != nil {
		return fmt.Errorf("decode MAGUS_SIGNING_KEY: %w", err)
	}
	if len(keyBytes) != ed25519.PrivateKeySize {
		return fmt.Errorf("MAGUS_SIGNING_KEY must be %d bytes (%d hex chars), got %d bytes",
			ed25519.PrivateKeySize, ed25519.PrivateKeySize*2, len(keyBytes))
	}
	sigPath := idxPath + ".sig"
	if err := os.WriteFile(sigPath, ed25519.Sign(ed25519.PrivateKey(keyBytes), data), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", sigPath, err)
	}

	// Self-check against the key BINARIES carry, not against the one that just signed:
	// that is the only pair whose disagreement strands clients, and it is what
	// release_sign() checks for SHA256SUMS.
	pubKey, err := releaseVerifyKey()
	if err != nil {
		return err
	}
	if err := verifyIndexSigFile(outDir, pubKey); err != nil {
		return err
	}
	fmt.Printf("signed %s -> %s\n", idxPath, sigPath)
	return nil
}

// overrideVerifyPubKey lets tests substitute a known keypair for the embedded
// release key, which has no corresponding private key in this repo.
var overrideVerifyPubKey ed25519.PublicKey

// releaseVerifyKey is the key a release self-check verifies against: the ring's
// ACTIVE key, not the whole ring. The ring exists so a client can accept a signature
// from a key that is not the current signer; a release that just signed something has
// no such latitude, and accepting a standby key here would let a mis-set
// MAGUS_SIGNING_KEY publish quietly.
func releaseVerifyKey() (ed25519.PublicKey, error) {
	if overrideVerifyPubKey != nil {
		return overrideVerifyPubKey, nil
	}
	active, err := selfupdate.ReleaseKeys().Active()
	if err != nil {
		return nil, err
	}
	return active.Pub, nil
}

// notesFromBodyString parses a trimmed body into structured notes sections.
func notesFromBodyString(body string) ReleaseNotes {
	var notes ReleaseNotes
	var section string
	var items []string

	flush := func() {
		if len(items) == 0 {
			return
		}
		switch strings.ToLower(section) {
		case "added":
			notes.Added = append(notes.Added, items...)
		case "changed":
			notes.Changed = append(notes.Changed, items...)
		case "deprecated":
			notes.Deprecated = append(notes.Deprecated, items...)
		case "removed":
			notes.Removed = append(notes.Removed, items...)
		case "fixed":
			notes.Fixed = append(notes.Fixed, items...)
		case "security":
			notes.Security = append(notes.Security, items...)
		}
		items = nil
	}

	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "### ") {
			flush()
			section = strings.TrimSpace(line[4:])
			items = nil
		} else if strings.HasPrefix(line, "- ") {
			items = append(items, strings.TrimPrefix(line, "- "))
		} else if len(items) > 0 && (strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "\t")) {
			// Continuation of the previous item.
			items[len(items)-1] += "\n" + strings.TrimPrefix(line, "  ")
		}
	}
	flush()
	return notes
}

// scanReleaseArtifacts hashes every release asset in dir, in name order so two scans of
// one directory produce the same list and can be compared.
func scanReleaseArtifacts(dir, version string) ([]ReleaseArtifact, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read artifacts dir %s: %w", dir, err)
	}
	var artifacts []ReleaseArtifact
	for _, e := range entries {
		if e.IsDir() || !isReleaseAsset(e.Name()) {
			continue
		}
		size, digest, err := fileSizeAndSHA256(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, fmt.Errorf("hash %s: %w", e.Name(), err)
		}
		artifacts = append(artifacts, ReleaseArtifact{
			Name:     e.Name(),
			Platform: platformFromName(e.Name(), version),
			Size:     fmt.Sprintf("%d", size),
			SHA256:   digest,
		})
	}
	// An empty artifacts list means the directory contained no release assets, which is
	// almost certainly a path mistake rather than a valid hollow release.
	//
	// magus-release.pem used to be appended here, sizeless and hashless. No release
	// since v0.1.0 has published such an asset (release.yaml uploads the tarballs and
	// the SHA256SUMS pair, nothing else), so the entry named a download that 404s, in a
	// file whose whole purpose is telling a client what it may fetch.
	if len(artifacts) == 0 {
		return nil, fmt.Errorf("no release artifacts found in %s (expected *.tar.gz or SHA256SUMS)", dir)
	}
	slices.SortFunc(artifacts, func(a, b ReleaseArtifact) int { return strings.Compare(a.Name, b.Name) })
	return artifacts, nil
}

// artifactDiff describes how a committed manifest's artifacts differ from a fresh scan,
// or "" when they name the same bytes. It reports every disagreement rather than the
// first, because one mismatched digest and all of them mean different things.
//
// Only the identity fields are compared: Date moves on a rerun and says nothing about the
// bytes, and the notes cannot be recomputed once the fragments are deleted.
func artifactDiff(committed, scanned []ReleaseArtifact) string {
	key := func(xs []ReleaseArtifact) map[string]ReleaseArtifact {
		m := make(map[string]ReleaseArtifact, len(xs))
		for _, a := range xs {
			m[a.Name] = a
		}
		return m
	}
	was, now := key(committed), key(scanned)
	var diffs []string
	for name, a := range was {
		b, ok := now[name]
		if !ok {
			diffs = append(diffs, fmt.Sprintf("%s in the manifest but absent from the build", name))
			continue
		}
		if a.SHA256 != b.SHA256 {
			diffs = append(diffs, fmt.Sprintf("%s sha256 %s -> %s", name, a.SHA256, b.SHA256))
		}
		if a.Size != b.Size {
			diffs = append(diffs, fmt.Sprintf("%s size %s -> %s", name, a.Size, b.Size))
		}
	}
	for name := range now {
		if _, ok := was[name]; !ok {
			diffs = append(diffs, fmt.Sprintf("%s built now but absent from the manifest", name))
		}
	}
	slices.Sort(diffs)
	return strings.Join(diffs, ", ")
}

// isReleaseAsset reports whether a filename looks like a release artifact.
func isReleaseAsset(name string) bool {
	if strings.HasSuffix(name, ".tar.gz") {
		return true
	}
	if name == "SHA256SUMS" || name == "SHA256SUMS.sig" {
		return true
	}
	return false
}

// platformFromName infers the platform string from a tarball filename of any tool a
// release ships. For example, "magus_v0.2.0_linux_amd64.tar.gz" and
// "proofread_v0.2.0_linux_amd64_static.tar.gz" both become "linux/amd64".
func platformFromName(name, version string) string {
	// Strip the "<tool>_<version>_" prefix and ".tar.gz" suffix.
	tool, rest, found := strings.Cut(name, fmt.Sprintf("_%s_", version))
	if !found || tool == "" || strings.Contains(tool, "_") || !strings.HasSuffix(rest, ".tar.gz") {
		return ""
	}
	mid := strings.TrimSuffix(rest, ".tar.gz")
	// mid is e.g. "linux_amd64", or "linux_amd64_static" for the marked variant. Strip a
	// trailing variant token first: both variants describe the SAME platform, and without
	// this the SplitN below yields "linux/amd64_static" as the platform string.
	// Both separators, because the scheme changed: releases through v0.3.0 wrote
	// `-static` / `-cgo`, later ones write `_static`. Stripping only the current spelling
	// yields "darwin/arm64-static" as a platform for every asset already published.
	for _, variant := range []string{"_static", "_dynamic", "-static", "-dynamic", "-cgo"} {
		mid = strings.TrimSuffix(mid, variant)
	}
	parts := strings.SplitN(mid, "_", 2)
	if len(parts) == 2 {
		return fmt.Sprintf("%s/%s", parts[0], parts[1])
	}
	return mid
}

// fileSizeAndSHA256 returns the byte size and lowercase hex SHA-256 of a file.
func fileSizeAndSHA256(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()

	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

// verifyIndexSig verifies index.json against index.json.sig using the embedded
// release public key. Used in tests and by consumers.
func verifyIndexSig(data, sig []byte, pubKey ed25519.PublicKey) bool {
	return ed25519.Verify(pubKey, data, sig)
}

// verifyIndexSigFile verifies outDir/index.json against outDir/index.json.sig.
func verifyIndexSigFile(outDir string, pubKey ed25519.PublicKey) error {
	idxPath := filepath.Join(outDir, "index.json")
	sigPath := idxPath + ".sig"

	data, err := os.ReadFile(idxPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", idxPath, err)
	}
	sig, err := os.ReadFile(sigPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", sigPath, err)
	}
	if !verifyIndexSig(data, sig, pubKey) {
		return fmt.Errorf("index.json signature verification failed")
	}
	return nil
}
