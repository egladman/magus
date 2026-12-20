//go:build !noselfupdate

package selfupdate

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/types"
)

// Overridable for tests (unexported; test files set them directly).
var (
	overrideKeys         Keyring
	overrideClient       *http.Client
	overrideDiscoveryURL string
)

func activeOptions() Options {
	opts := Options{DiscoveryURL: overrideDiscoveryURL, HTTPClient: overrideClient}
	if overrideKeys != nil {
		opts.Keys = overrideKeys
	} else {
		opts.Keys = ReleaseKeys()
	}
	return opts
}

// discoveryHost returns the hostname a release index fetch will use, mirroring
// Options.discoveryURL's precedence (explicit opts.DiscoveryURL, then
// MAGUS_UPDATE_URL, then the default site) so the confirmation prompt names the
// actual source instead of assuming GitHub, which only ever hosts the artifacts.
func discoveryHost(opts Options) string {
	raw := opts.DiscoveryURL
	if raw == "" {
		raw = os.Getenv("MAGUS_UPDATE_URL")
	}
	if raw == "" {
		raw = DefaultDiscoveryURL
	}
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return raw
}

// releaseArch returns the architecture token release assets are named with. That is
// runtime.GOARCH everywhere except 32-bit ARM, where the release ships one asset per
// GOARM level because neither binary serves the other's hardware. Go records GOARM in
// the build info, so a running binary can name its own asset without the magusfile
// having to stamp the level in via ldflags.
func releaseArch() string {
	var goarm string
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "GOARM" {
				goarm = s.Value
				break
			}
		}
	}
	return archToken(runtime.GOARCH, goarm)
}

// archToken is releaseArch's logic over explicit inputs, so the arm cases are testable
// from any host. goarm is the raw build-info value, which may be empty or carry
// options ("7,softfloat").
func archToken(goarch, goarm string) string {
	if goarch != "arm" {
		return goarch
	}
	// A release publishes at most two 32-bit ARM assets (.github/workflows/release.yaml,
	// which currently publishes neither), so only those two names may be requested.
	// Every other input (no recorded level, or a level such as 5 that the release does
	// not build) resolves to armv6, which also runs on ARMv7 hardware. Echoing the level
	// back as "armv5" would name an asset that does not exist, turning a working update
	// into a download failure.
	if level, _, _ := strings.Cut(goarm, ","); level == "7" {
		return "armv7"
	}
	return "armv6"
}

// The flags `magus self update` binds, as the errors that name a remedy spell them.
const (
	flagVersion = "version"
	flagForce   = "force"
)

// What an Update did.
const (
	OutcomeChecked   = "checked"
	OutcomeDryRun    = "dry-run"
	outcomeInstalled = "installed"
)

// Request is one `magus self update`.
type Request struct {
	// Current is the running build's version; "unknown" is a dev build.
	Current string
	// Version names the release to install; empty selects the newest stable one.
	Version string
	// Local selects a trusted file instead of a release.
	Local  string
	SHA256 string
	BinDir string
	// Check selects a release. DryRun verifies a release or resolves local paths.
	Check, DryRun bool
	// Force allows a downgrade, a reinstall and an unversioned build's auto-select.
	Force bool
	// Confirm approves a signed release. ConfirmLocal approves the staged bytes.
	Confirm      func(version, source, target string) error
	ConfirmLocal func(result Result) error
}

// Result is what an Update did and to which release.
type Result struct {
	Current string
	Latest  string
	Local   string
	SHA256  string
	Path    string
	Outcome string
}

func updateLocal(ctx context.Context, req Request) (Result, error) {
	if req.Version != "" || req.Force || req.Check {
		return Result{}, fmt.Errorf("magus self update: --version, --force and --check apply only to releases")
	}
	source, err := filepath.Abs(req.Local)
	if err != nil {
		return Result{}, err
	}
	source, err = filepath.EvalSymlinks(source)
	if err != nil {
		return Result{}, err
	}
	info, err := os.Stat(source)
	if err != nil {
		return Result{}, err
	}
	if !info.Mode().IsRegular() {
		return Result{}, fmt.Errorf("expected a regular file at %q", source)
	}
	target, err := ResolveTargetPath(req.BinDir)
	if err != nil {
		return Result{}, err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(target))
	if err != nil {
		return Result{}, err
	}
	target = filepath.Join(dir, filepath.Base(target))
	result := Result{Current: req.Current, Local: source, Path: target, Outcome: OutcomeDryRun}
	checkDigest := func(digest string) error {
		if req.SHA256 != "" && !strings.EqualFold(req.SHA256, digest) {
			return fmt.Errorf("SHA-256 mismatch for %q: got %s, expected %q", source, digest, req.SHA256)
		}
		result.SHA256 = digest
		return nil
	}
	if req.DryRun {
		digest, err := fileDigest(source)
		if err != nil {
			return Result{}, err
		}
		if err := checkDigest(digest); err != nil {
			return Result{}, err
		}
		return result, nil
	}
	if req.ConfirmLocal == nil {
		return Result{}, fmt.Errorf("installing a local build requires confirmation")
	}
	src, err := os.Open(source)
	if err != nil {
		return Result{}, err
	}
	defer src.Close()
	approve := func(digest string) error {
		if err := checkDigest(digest); err != nil {
			return err
		}
		return req.ConfirmLocal(result)
	}
	err = placeInto(ctx, src, target, approve, func(candidate string) error {
		data, err := exec.CommandContext(ctx, candidate, "version", "-o", "json").Output()
		if err != nil {
			return fmt.Errorf("%s did not report its version: %w", source, err)
		}
		var stamp types.BuildStamp
		if err := json.Unmarshal(data, &stamp); err != nil {
			return fmt.Errorf("%s reported an unreadable version: %w", source, err)
		}
		result.Latest = stamp.Commit
		return types.MagusBuildFromContext(ctx).AcceptsReplacement(stamp)
	})
	if err != nil {
		return Result{}, fmt.Errorf("apply local update: %w", err)
	}
	result.Outcome = outcomeInstalled
	return result, nil
}

// Update installs a signed release or a trusted local build. The signed index
// selects stable releases by default. Naming a prerelease opts into it.
// A local build bypasses discovery and needs confirmation before its probe.
func Update(ctx context.Context, req Request) (Result, error) {
	if req.Local != "" {
		return updateLocal(ctx, req)
	}
	if req.SHA256 != "" {
		return Result{}, fmt.Errorf("--sha256 requires a local file path")
	}
	current := req.Current
	if req.Version != "" && !strings.HasPrefix(req.Version, "v") {
		req.Version = "v" + req.Version
	}

	opts := activeOptions()

	// Fetch and verify the release index. Fails closed on unreachable or bad sig.
	idx, err := FetchAndVerifyIndex(ctx, opts)
	if err != nil {
		return Result{}, fmt.Errorf("fetch release index: %w", err)
	}

	// Everything fetched from here on is verified against the ring MINUS whatever the
	// signed index revoked. A binary built trusting a key the publisher revoked learns
	// about it here and nowhere else.
	opts.Keys = opts.Keys.Without(idx.Revoked)

	rel, err := SelectRelease(idx, req.Version)
	if err != nil {
		return Result{}, err
	}

	if req.Check {
		return Result{Current: current, Latest: rel.Version, Outcome: OutcomeChecked}, nil
	}

	// Downgrade/freeze protection.
	// An explicit version is a request; allow downgrade only with it or Force.
	// Without one (auto-latest), never silently downgrade.
	if current == "unknown" {
		// Dev build: there is no running version to compare against, so
		// auto-latest could silently install anything, including an older
		// release mislabeled by a compromised or stale index. Require an
		// explicit choice instead of guessing.
		if !req.Force && req.Version == "" {
			return Result{}, fmt.Errorf(
				"running build is unversioned (dev build): refusing to auto-select a release, "+
					"use --%s to install a specific release, or --%s to proceed anyway",
				flagVersion, flagForce,
			)
		}
	} else if !req.Force {
		switch Compare(rel.Version, current) {
		case 0:
			return Result{}, fmt.Errorf("magus self update: already running %s (use --%s to reinstall)", current, flagForce)
		case -1:
			if req.Version == "" {
				// Auto-latest is below running: refuse unconditionally unless forced.
				if _, stable := types.ParseVersion(current); !stable {
					return Result{}, fmt.Errorf(
						"you are running prerelease %s and automatic updates follow stable releases only, "+
							"the newest stable release is %s, "+
							"name a later prerelease with --%s, or use --%s %s --%s to return to stable",
						current, rel.Version, flagVersion,
						flagVersion, rel.Version, flagForce,
					)
				}
				return Result{}, fmt.Errorf(
					"index advertises %s but you are running %s: refusing downgrade, "+
						"use --%s %s to install a specific older release, or --%s to override",
					rel.Version, current, flagVersion, rel.Version, flagForce,
				)
			}
			// Explicit version downgrade: still require Force.
			return Result{}, fmt.Errorf(
				"target %s is older than current %s (use --%s to allow downgrade)",
				rel.Version, current, flagForce,
			)
		}
	}

	assetName := fmt.Sprintf("magus_%s_%s_%s_static.tar.gz", rel.Version, runtime.GOOS, releaseArch())
	assets, err := FindAssets(rel, assetName)
	if err != nil {
		return Result{}, err
	}

	manifest, err := FetchAndVerifyManifest(ctx, assets.Sums, assets.Sig, opts)
	if err != nil {
		return Result{}, fmt.Errorf("manifest verification failed: %w", err)
	}
	if manifest.Version != rel.Version {
		// assetName was built from rel.Version; the tarball's hash is only
		// trustworthy under the SHA256SUMS that was signed for that same
		// version. A mismatch means a stale or tampered index/manifest pair.
		return Result{}, fmt.Errorf(
			"release index advertises %s but the signed SHA256SUMS manifest is for %s: refusing to install",
			rel.Version, manifest.Version,
		)
	}

	binary, err := FetchAndVerifyTarball(ctx, assets.Tarball, assetName, manifest, opts)
	if err != nil {
		return Result{}, fmt.Errorf("tarball verification failed: %w", err)
	}

	targetPath, err := ResolveTargetPath(req.BinDir)
	if err != nil {
		return Result{}, err
	}

	if req.DryRun {
		return Result{Current: current, Latest: manifest.Version, Path: targetPath, Outcome: OutcomeDryRun}, nil
	}

	err = placeInto(ctx, binary, targetPath, nil, func(candidate string) error {
		if err := req.Confirm(manifest.Version, discoveryHost(opts), targetPath); err != nil {
			return err
		}
		version, err := exec.CommandContext(ctx, candidate, "version", "-o", "name").Output()
		if err != nil {
			return fmt.Errorf("probe signed release %s: %w", manifest.Version, err)
		}
		if got := strings.TrimSpace(string(version)); got != manifest.Version {
			return fmt.Errorf("signed release %s reports version %q", manifest.Version, got)
		}
		return nil
	})
	if err != nil {
		return Result{}, fmt.Errorf("apply update: %w", err)
	}
	return Result{Current: current, Latest: manifest.Version, Path: targetPath, Outcome: outcomeInstalled}, nil
}
