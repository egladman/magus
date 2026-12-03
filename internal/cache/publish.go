package cache

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"path"
	"path/filepath"
	"strings"

	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/secrets"
	"github.com/egladman/magus/types"
)

// An OUTPUT BUNDLE is how one run's captured output travels to another machine on
// purpose, as opposed to riding along with a replayable cache entry.
//
// It exists because the two things a team wants to share are asymmetric. A PASSING
// run's output travels automatically inside the remote cache artifact, because that
// artifact is going to be pushed anyway. A FAILING run is never cached and never
// pushed, and a failure is the output humans most want to hand to a teammate. So
// publishing is explicit (`magus query output <ref> --publish`), and what it uploads
// is deliberately NOT a cache artifact:
//
//   - It carries no manifest and no cas blobs, so it can never be imported as a
//     replayable entry. A published failure cannot become someone's "successful"
//     cached build, whatever the backend is asked for.
//   - It is stored under its own key space (bundleProject), so it cannot collide
//     with, or be mistaken for, the artifact for the same cache key.
//   - It is signed with the same key and verified with the same trust set, so an
//     untrusted or tampered bundle is refused exactly as an artifact would be.
//
// The bytes still leave the machine, which is why nothing here is automatic: a
// failing run's output can contain anything the target printed.

// bundleProject is the pseudo-project path output bundles are stored under, keeping
// them in a namespace no real project can occupy (a project path is workspace-
// relative and never begins with "@"). The remote backend sees an ordinary
// (project, key) pair and needs no new capability.
const bundleProject = "@outputs"

// bundleManifestName is the bundle's descriptor member. Named distinctly from the
// artifact's "manifests/..." tree so no reader can confuse the two object types.
const bundleManifestName = "output.json"

// OutputBundle is the metadata half of a published output: the run's descriptor plus
// the key inputs behind it. The captured bytes travel beside it as a separate member.
type OutputBundle struct {
	Schema     string           `json:"schema"`
	Descriptor OutputDescriptor `json:"descriptor"`
	KeyInputs  []string         `json:"key_inputs,omitempty"`
}

// bundleSchema is the OutputBundle wire version.
const bundleSchema = "magus.output-bundle/v1alpha1"

// bundleOutputName is the member holding the captured output bytes verbatim.
const bundleOutputName = "output.log"

// PublishOutput uploads the run behind ref as a signed output bundle, so another
// machine can resolve that exact ref. Passing runs already travel with the cache
// artifact; this is what makes a FAILING run shareable, and it is always explicit.
// It errors when no remote backend is configured, when this run may not write the
// remote tier (a bundle is a remote write like any other, so remote writes off means
// off for this verb too), when the backend is inactive, or when the cache holds no
// signing key (an unsigned bundle no consumer would accept).
func (c *Cache) PublishOutput(ctx context.Context, ref string) (string, error) {
	if c.remote == nil {
		return "", errors.New("cache: no remote backend configured")
	}
	if !c.remote.writes() {
		return "", fmt.Errorf("cache: publishing writes the remote tier, which this run may not write (%s)", c.remote.off)
	}
	if !c.remote.backend.Active(ctx) {
		return "", errors.New("cache: remote backend is not active in this environment")
	}
	if c.signer == nil {
		return "", errors.New("cache: publishing needs a signing key (MAGUS_CACHE_SIGNING_KEY), an unsigned bundle would be refused on import")
	}
	if c.outputs == nil {
		return "", errors.New("cache: no output store, Cache must be built via cache.Open (this is a magus bug, not a workspace problem, file an issue)")
	}
	data, desc, err := c.outputs.ByRef(ref)
	if err != nil {
		return "", err
	}
	if desc.Ref == "" {
		return "", fmt.Errorf("cache: ref %q has no descriptor to publish", ref)
	}
	lines, _ := c.outputs.KeyInputsByRef(ref) // absent is fine: the bytes are the point
	bundle := OutputBundle{Schema: bundleSchema, Descriptor: desc, KeyInputs: lines}
	meta, err := json.Marshal(bundle)
	if err != nil {
		return "", err
	}

	meta, err = secrets.Redact(ctx, meta)
	if err != nil {
		return "", err
	}
	data, err = secrets.Redact(ctx, data)
	if err != nil {
		return "", err
	}

	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		err := writeSignedPair(c.signer, pw, domainBundle, bundleManifestName, meta, bundleOutputName, data)
		_ = pw.CloseWithError(err)
		errCh <- err
	}()
	putErr := c.remote.backend.PutArtifact(ctx, bundleProject, desc.Ref, pr)
	_ = pr.CloseWithError(putErr)
	if writeErr := <-errCh; writeErr != nil {
		return "", writeErr
	}
	// Already present is the same bundle: a ref names one execution.
	if putErr != nil && !errors.Is(putErr, types.ErrCacheExists) {
		return "", putErr
	}
	return desc.Ref, nil
}

// writeSignedPair streams a gzip-tar of two members, a metadata document and a
// payload, then a signature over both under domain. With no signer the pair goes
// unsigned, which only an explicitly insecure remote accepts.
func writeSignedPair(s *signer, w io.Writer, domain, metaName string, meta []byte, payloadName string, payload []byte) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	add := func(name string, data []byte) error {
		if err := tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeReg, Name: name, Size: int64(len(data)), Mode: 0o644,
		}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	if err := add(metaName, meta); err != nil {
		return err
	}
	if err := add(payloadName, payload); err != nil {
		return err
	}
	if s != nil {
		sum := sha256.Sum256(payload)
		sig, err := s.sign(domain, meta, map[string]string{payloadName: hex.EncodeToString(sum[:])})
		if err != nil {
			return err
		}
		if err := add(sigFileName, sig); err != nil {
			return err
		}
	}
	return errors.Join(tw.Close(), gz.Close())
}

// readSignedPair parses a stream writeSignedPair produced and returns its two members
// only once the signature verifies against the trust set and covers the payload
// received. With no trust set (an explicitly insecure remote) nothing is verified,
// unless requireTrust refuses that outright.
func (c *Cache) readSignedPair(r io.Reader, domain, metaName, payloadName string, requireTrust bool) (meta, payload []byte, err error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, nil, fmt.Errorf("gzip: %w", err)
	}
	defer gz.Close()

	var sigBytes []byte
	budget := c.importLimit()
	members := 0
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("tar: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		// Zero-byte members draw nothing from the byte budget, so cap the COUNT too:
		// the store is untrusted and this loop runs before the signature gate.
		if members++; members > maxImportMembers {
			return nil, nil, fmt.Errorf("too many members (>%d)", maxImportMembers)
		}
		buf, err := readCapped(tr, &budget)
		if err != nil {
			return nil, nil, err
		}
		switch path.Clean(hdr.Name) {
		case metaName:
			meta = buf
		case payloadName:
			payload = buf
		case sigFileName:
			sigBytes = buf
		}
	}
	if meta == nil {
		return nil, nil, errors.New("no metadata member")
	}
	if c.verifier == nil {
		if requireTrust {
			return nil, nil, errors.New("no trust set configured, refusing to read an unauthenticated object")
		}
		return meta, payload, nil
	}
	if sigBytes == nil {
		return nil, nil, errors.New("unsigned, refusing an unauthenticated object, ask the publisher to set MAGUS_CACHE_SIGNING_KEY and republish")
	}
	sum := sha256.Sum256(payload)
	if err := c.verifier.verify(domain, sigBytes, meta, map[string]string{payloadName: hex.EncodeToString(sum[:])}); err != nil {
		return nil, nil, err
	}
	return meta, payload, nil
}

// fetchBundle resolves a ref against the remote bundle namespace, verifying the
// signature before returning anything. It is the remote half of ByRef: consulted only
// when the local store has no such ref. A ref must be exact here: a remote store
// cannot be scanned for prefixes the way a local directory can.
func (c *Cache) fetchBundle(ctx context.Context, ref string) ([]byte, OutputBundle, error) {
	if c.remote == nil || !c.remote.backend.Active(ctx) {
		return nil, OutputBundle{}, fs.ErrNotExist
	}
	r, err := c.remote.backend.GetArtifact(ctx, bundleProject, ref)
	if errors.Is(err, types.ErrCacheMiss) {
		return nil, OutputBundle{}, fs.ErrNotExist
	}
	if err != nil {
		return nil, OutputBundle{}, err
	}
	defer r.Close()
	data, b, err := c.readBundle(r)
	if err != nil {
		return nil, OutputBundle{}, err
	}
	if b.Descriptor.Ref != ref {
		return nil, OutputBundle{}, fmt.Errorf("output bundle: asked for ref %q, the store answered with %q", ref, b.Descriptor.Ref)
	}
	return data, b, nil
}

// singleSegment errors unless name can be one path element under a directory it is
// joined to: non-empty, no separator of either kind, and not a dot element.
func singleSegment(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`+"\x00") {
		return fmt.Errorf("%q is not a single path segment", name)
	}
	return nil
}

// readBundle parses and authenticates a bundle stream. Nothing is returned unless the
// signature verifies against the trust set and covers the output bytes received.
func (c *Cache) readBundle(r io.Reader) ([]byte, OutputBundle, error) {
	meta, output, err := c.readSignedPair(r, domainBundle, bundleManifestName, bundleOutputName, true)
	if err != nil {
		return nil, OutputBundle{}, fmt.Errorf("output bundle: %w", err)
	}
	var b OutputBundle
	if err := json.Unmarshal(meta, &b); err != nil {
		return nil, OutputBundle{}, fmt.Errorf("output bundle: parse: %w", err)
	}
	if b.Schema != bundleSchema {
		return nil, OutputBundle{}, fmt.Errorf("output bundle: unsupported schema %q (this magus reads %q)", b.Schema, bundleSchema)
	}
	if b.Descriptor.Ref == "" {
		return nil, OutputBundle{}, errors.New("output bundle: descriptor carries no ref")
	}
	return output, b, nil
}

// OutputByRef resolves a ref to its captured bytes and descriptor, consulting the
// LOCAL store first and then, only if the ref is unknown here, the remote bundle
// namespace. That order matters: local is authoritative and free, and a remote lookup
// is a network call no one asked for until the answer is not here. A miss reports
// which stores were consulted, so "not found" never hides where magus looked.
func (c *Cache) OutputByRef(ctx context.Context, ref string) ([]byte, OutputDescriptor, error) {
	if c.outputs != nil {
		data, desc, err := c.outputs.ByRef(ref)
		if err == nil {
			return data, desc, nil
		}
		var amb *AmbiguousRefError
		if errors.As(err, &amb) {
			return nil, OutputDescriptor{}, err // a local prefix collision is the user's to resolve
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, OutputDescriptor{}, err
		}
	}
	if c.remote == nil {
		// Name the one store that was consulted rather than a bare not-exist, so the
		// message never implies a remote lookup that could not have happened.
		return nil, OutputDescriptor{}, &RefNotFoundError{Ref: ref, Stores: []string{LocalStore}}
	}
	data, bundle, err := c.fetchBundle(ctx, ref)
	if err == nil {
		// Keep what arrived: the ref now resolves locally, and `--identity` /
		// `describe target --cache --against` can explain a foreign run's key
		// without a second network round trip.
		c.storeFetchedBundle(ctx, data, bundle)
		return data, bundle.Descriptor, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, OutputDescriptor{}, &RefNotFoundError{Ref: ref, Stores: []string{LocalStore, "remote published outputs"}}
	}
	return nil, OutputDescriptor{}, err
}

// storeFetchedBundle files a verified remote bundle into the local output store, so a
// foreign ref behaves like a local one from then on. Best-effort: the caller already
// holds the bytes, and failing to cache them is not a retrieval failure.
func (c *Cache) storeFetchedBundle(ctx context.Context, data []byte, b OutputBundle) {
	if c.outputs == nil || b.Descriptor.Key == "" || b.Descriptor.Attempt == "" {
		return
	}
	if err := errors.Join(singleSegment(b.Descriptor.Key), singleSegment(b.Descriptor.Attempt)); err != nil {
		c.log.WarnContext(ctx, "cache.warn", slog.String("msg", fmt.Sprintf("not filing fetched output bundle %s: %v", b.Descriptor.Ref, err)))
		return
	}
	// Replaced by rename, as Persist writes them: newestAttemptBlob can pick a blob
	// before its descriptor lands, so one written in place is readable mid-write.
	dir := filepath.Join(c.outputs.outputsDir(), b.Descriptor.Key)
	if file.ReplaceFile(filepath.Join(dir, b.Descriptor.Attempt+outExt), data, 0o644) != nil {
		return
	}
	if meta, err := json.Marshal(b.Descriptor); err == nil {
		if meta, err = secrets.Redact(ctx, meta); err == nil {
			_ = file.ReplaceFile(filepath.Join(dir, b.Descriptor.Attempt+descExt), meta, 0o644)
		}
	}
	if len(b.KeyInputs) > 0 {
		// Already masked and redacted by the publisher; PersistKeyInputs is idempotent
		// over an already-masked set.
		_ = c.outputs.PersistKeyInputs(ctx, b.Descriptor.Key, b.KeyInputs)
	}
}

// LocalStore names this checkout's output store in a [RefNotFoundError].
const LocalStore = "local cache"

// RefNotFoundError reports a ref that resolved in none of the stores consulted, and
// names them. "Not found" is only actionable if the reader knows where magus looked;
// a foreign ref that was never published looks identical to a mistyped one otherwise.
type RefNotFoundError struct {
	Ref    string
	Stores []string
	// UnreadCheckout is another checkout the session store says ran Ref and whose store
	// was not read: gone from disk, or with a config that does not load. Empty when none
	// is recorded, or when every recorded one was read (Stores names it) and missed. A
	// ref lives in the store of the checkout that ran it, so naming that checkout is the
	// whole remedy.
	UnreadCheckout string
	// UnreadCheckoutGone reports that UnreadCheckout is no longer on disk.
	UnreadCheckoutGone bool
}

func (e *RefNotFoundError) Error() string {
	msg := fmt.Sprintf("no stored output for ref %q, consulted %s", e.Ref, strings.Join(e.Stores, ", "))
	switch {
	case e.UnreadCheckout == "":
		return msg + fmt.Sprintf("; if another checkout ran it, read it there with `magus query output %s`", e.Ref)
	case e.UnreadCheckoutGone:
		return msg + fmt.Sprintf("; it was recorded by %s, which is no longer on disk; if that checkout is restored, `cd %s && magus query output %s` reads it", e.UnreadCheckout, e.UnreadCheckout, e.Ref)
	default:
		return msg + fmt.Sprintf("; it was recorded by %s; read it there with `cd %s && magus query output %s`", e.UnreadCheckout, e.UnreadCheckout, e.Ref)
	}
}

// Is reports RefNotFoundError as fs.ErrNotExist, so existing not-found handling
// (the CLI's MGS8001 path) keeps working while the message gains the store list.
func (e *RefNotFoundError) Is(target error) bool { return target == fs.ErrNotExist }
