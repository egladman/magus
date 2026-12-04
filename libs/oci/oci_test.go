package oci

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	codecjson "github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/secrets"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPullAnonymouslyFromGHCR is the one test that proves the anonymous path against a
// REAL registry, which is the half of this package a unit test cannot speak to: whether
// ghcr.io hands a token to a caller with no credentials, and whether the blob GET
// survives the redirect to wherever it actually stores bytes.
//
// It is opt-in. `MAGUS_OCI_LIVE=1` runs it; every other run skips, so the gate never
// depends on a third party being up or on this machine having a network.
func TestPullAnonymouslyFromGHCR(t *testing.T) {
	if os.Getenv("MAGUS_OCI_LIVE") == "" {
		t.Skip("set MAGUS_OCI_LIVE=1 to reach ghcr.io")
	}
	c := &Client{HTTP: &http.Client{Timeout: 30 * time.Second}}

	ref, err := ParseReference("ghcr.io/homebrew/core/git:latest")
	require.NoError(t, err)

	// No credentials are set on the client on purpose: an unauthenticated reader is the
	// only case that matters for a published graph, and it is the case a token-less
	// client gets 401 on.
	auth, err := c.authorize(t.Context(), ref, ref.scope("pull"))
	require.NoError(t, err, "ghcr.io must issue an anonymous pull token for a public repository")
	assert.True(t, strings.HasPrefix(auth, "Bearer "), auth)
}

// TestParseReference pins the shapes, including the two this deliberately refuses: a
// missing tag (a publish that retagged latest by accident is not undoable) and a bare
// repository with no registry host.
func TestParseReference(t *testing.T) {
	ref, err := ParseReference("ghcr.io/egladman/magus/knowledge-graph:v1")
	require.NoError(t, err)
	assert.Equal(t, Reference{Registry: "ghcr.io", Repository: "egladman/magus/knowledge-graph", Tag: "v1"}, ref)
	assert.Equal(t, "ghcr.io/egladman/magus/knowledge-graph:v1", ref.String())

	// localhost is a registry host without a dot, the one exception every container
	// runtime makes, so a local registry is reachable by the name people actually type.
	local, err := ParseReference("localhost:5000/egladman/magus:v1")
	require.NoError(t, err)
	assert.Equal(t, Reference{Registry: "localhost:5000", Repository: "egladman/magus", Tag: "v1"}, local)

	for _, bad := range []string{
		"ghcr.io/egladman/magus",  // no tag
		"ghcr.io/egladman/magus:", // empty tag
		"egladman/magus:v1",       // no registry host
		"egladman/magus/graph:v1", // still no host, however many segments follow
		"",
	} {
		_, err := ParseReference(bad)
		assert.Error(t, err, "%q must not parse", bad)
	}
}

// TestEmptyConfigPayloadMatchesTheSpecDescriptor checks the two bytes this package
// uploads against the descriptor the spec fixes for them. The descriptor is the spec's
// own value, so a mismatch means the PAYLOAD drifted, and every manifest written after
// that would name a config blob no registry holds.
func TestEmptyConfigPayloadMatchesTheSpecDescriptor(t *testing.T) {
	assert.Equal(t, ocispec.DescriptorEmptyJSON.Digest, digest.FromBytes(emptyConfigPayload))
	assert.Equal(t, ocispec.DescriptorEmptyJSON.Size, int64(len(emptyConfigPayload)))
	assert.Equal(t, ocispec.MediaTypeEmptyJSON, ocispec.DescriptorEmptyJSON.MediaType)
}

// inMemoryRegistry is enough of the v2 API to push and pull: a token endpoint, the two-step
// blob upload, and tag- or digest-addressed manifests. It serves TLS because the client addresses
// every registry as https, and httptest's own client trusts its certificate.
type inMemoryRegistry struct {
	srv   *httptest.Server
	mu    sync.Mutex
	blobs map[string][]byte
	tags  map[string][]byte
	// uploads counts blob upload sessions started.
	uploads int
	// tokenAuth records the Authorization header of each token request.
	tokenAuth []string
	// pings counts unauthenticated /v2/ requests.
	pings int
	// realm, when set, replaces the challenge's own /token realm; basicOnly answers
	// with a Basic challenge instead of a Bearer one.
	realm     string
	basicOnly bool
	// manifestAuth records the Authorization header of each manifest request.
	manifestAuth []string
	// pageSize, when set, paginates tags/list through a relative Link header.
	pageSize int
	// link, when set, replaces the Link header tags/list would send.
	link string

	// requests counts every request the registry received.
	requests int
	// types holds the Content-Type each manifest was pushed with, by tag and digest.
	types map[string]string
	// accept records the Accept header of each manifest GET.
	accept []string
	// blobAuth records the Authorization header of each blob GET.
	blobAuth []string
	// enforceAuth makes manifest and blob requests need a token issued by /token and not
	// since expired.
	enforceAuth bool
	valid       map[string]bool
	issued      int
	// rejectTokens makes /token issue tokens the registry then refuses.
	rejectTokens bool
	// blobRedirect, when set, answers a blob GET with a 307 to this base URL.
	blobRedirect string
	// uploadLocation, when set, replaces the upload session's Location.
	uploadLocation string
	// dockerDigest, when set, supplies the Docker-Content-Digest of a manifest PUT.
	dockerDigest func(body []byte) string
	// referrersAPI serves GET /referrers/<digest> and answers a PUT of a manifest with a
	// subject with OCI-Subject; without it the referrers endpoint is a 404.
	referrersAPI bool
	// intercept, when set, sees each request first and answers it itself by returning
	// true. The caller holds r.mu.
	intercept func(w http.ResponseWriter, req *http.Request) bool
	// partial holds the bytes the open upload session has received.
	partial []byte
	// patches records the Content-Range of each chunk sent; mounts each mount asked, as
	// from@digest; tokenScopes the scopes of each token request, space-separated.
	patches     []string
	mounts      []string
	tokenScopes []string
	// refuseMounts answers a mount with an upload session; chunkMinLength, when set, is
	// the OCI-Chunk-Min-Length an upload session names; dropNextChunk answers the next
	// PATCH with 416 without keeping it.
	refuseMounts   bool
	chunkMinLength string
	dropNextChunk  bool
}

// expire invalidates every token issued so far.
func (r *inMemoryRegistry) expire() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.valid = map[string]bool{}
}

func (r *inMemoryRegistry) authorized(req *http.Request) bool {
	return !r.enforceAuth || r.valid[strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")]
}

func newInMemoryRegistry(t *testing.T) *inMemoryRegistry {
	r := &inMemoryRegistry{blobs: map[string][]byte{}, tags: map[string][]byte{}, types: map[string]string{}, valid: map[string]bool{}}
	r.srv = httptest.NewTLSServer(http.HandlerFunc(r.serve))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *inMemoryRegistry) client() *Client { return &Client{HTTP: r.srv.Client()} }

func (r *inMemoryRegistry) ref(repo, tag string) Reference {
	return Reference{Registry: strings.TrimPrefix(r.srv.URL, "https://"), Repository: repo, Tag: tag}
}

func (r *inMemoryRegistry) serve(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests++
	if r.intercept != nil && r.intercept(w, req) {
		return
	}
	p := req.URL.Path
	last := p[strings.LastIndex(p, "/")+1:]
	switch {
	case strings.Contains(p, "/referrers/"):
		r.serveReferrers(w, last)
	case p == "/v2/":
		r.pings++
		realm := fmt.Sprintf("https://%s/token", req.Host)
		if r.realm != "" {
			realm = r.realm
		}
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s",service="%s"`, realm, req.Host))
		if r.basicOnly {
			w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
		}
		w.WriteHeader(http.StatusUnauthorized)
	case p == "/token":
		r.tokenAuth = append(r.tokenAuth, req.Header.Get("Authorization"))
		r.tokenScopes = append(r.tokenScopes, strings.Join(req.URL.Query()["scope"], " "))
		r.issued++
		tok := fmt.Sprintf("issued-%d", r.issued)
		r.valid[tok] = !r.rejectTokens
		_, _ = fmt.Fprintf(w, `{"token":%q}`, tok)
	case strings.HasPrefix(p, "/upload/"):
		r.serveUpload(w, req)
	// Before the /blobs/ case, which its path also matches.
	case strings.HasSuffix(p, "/blobs/uploads/"):
		if mount := req.URL.Query().Get("mount"); mount != "" {
			r.mounts = append(r.mounts, fmt.Sprintf("%s@%s", req.URL.Query().Get("from"), mount))
			if _, held := r.blobs[mount]; held && !r.refuseMounts {
				w.WriteHeader(http.StatusCreated)
				return
			}
		}
		r.uploads++
		r.partial = nil
		location := "/upload/1"
		if r.uploadLocation != "" {
			location = r.uploadLocation
		}
		if r.chunkMinLength != "" {
			w.Header().Set("OCI-Chunk-Min-Length", r.chunkMinLength)
		}
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusAccepted)
	case strings.HasSuffix(p, "/tags/list"):
		r.serveTags(w, req)
	case strings.Contains(p, "/blobs/"):
		r.serveBlob(w, req, last)
	case strings.Contains(p, "/manifests/"):
		r.serveManifest(w, req, last)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// serveUpload answers the requests of an open upload session: a PATCH appends a chunk
// that starts where the last ended (else 416), a GET reports the bytes held, and a PUT
// closes it with the digest of everything sent. The caller holds r.mu.
func (r *inMemoryRegistry) serveUpload(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.Header().Set("Location", req.URL.Path)
	switch req.Method {
	case http.MethodPatch:
		r.patches = append(r.patches, req.Header.Get("Content-Range"))
		start, _, _ := strings.Cut(req.Header.Get("Content-Range"), "-")
		if start != fmt.Sprint(len(r.partial)) || r.dropNextChunk {
			r.dropNextChunk = false
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		r.partial = append(r.partial, body...)
		w.Header().Set("Range", fmt.Sprintf("0-%d", len(r.partial)-1))
		w.WriteHeader(http.StatusAccepted)
	case http.MethodGet:
		w.Header().Set("Range", fmt.Sprintf("0-%d", len(r.partial)-1))
		w.WriteHeader(http.StatusNoContent)
	default:
		whole := append(r.partial, body...)
		want := req.URL.Query().Get("digest")
		if digest.FromBytes(whole).String() != want {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		r.blobs[want] = whole
		r.partial = nil
		w.WriteHeader(http.StatusCreated)
	}
}

// serveBlob answers a blob GET or HEAD; the caller holds r.mu.
func (r *inMemoryRegistry) serveBlob(w http.ResponseWriter, req *http.Request, last string) {
	if !r.authorized(req) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if req.Method == http.MethodGet {
		r.blobAuth = append(r.blobAuth, req.Header.Get("Authorization"))
	}
	b, ok := r.blobs[last]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if req.Method == http.MethodHead {
		return
	}
	if r.blobRedirect != "" {
		w.Header().Set("Location", fmt.Sprintf("%s/%s", r.blobRedirect, last))
		w.WriteHeader(http.StatusTemporaryRedirect)
		return
	}
	_, _ = w.Write(b)
}

// serveManifest answers a manifest PUT or GET; the caller holds r.mu.
func (r *inMemoryRegistry) serveManifest(w http.ResponseWriter, req *http.Request, last string) {
	r.manifestAuth = append(r.manifestAuth, req.Header.Get("Authorization"))
	if !r.authorized(req) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if req.Method == http.MethodPut {
		body, _ := io.ReadAll(req.Body)
		d := digest.FromBytes(body).String()
		r.tags[last] = body
		// A registry also serves a manifest by its digest.
		r.tags[d] = body
		r.types[last], r.types[d] = req.Header.Get("Content-Type"), req.Header.Get("Content-Type")
		if r.dockerDigest != nil {
			w.Header().Set("Docker-Content-Digest", r.dockerDigest(body))
		}
		if subject := manifestSubject(body); r.referrersAPI && subject != "" {
			w.Header().Set("OCI-Subject", subject)
		}
		w.WriteHeader(http.StatusCreated)
		return
	}
	r.accept = append(r.accept, req.Header.Get("Accept"))
	b, ok := r.tags[last]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if ct := r.types[last]; ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	_, _ = w.Write(b)
}

func manifestSubject(body []byte) string {
	var m struct {
		Subject *ocispec.Descriptor `json:"subject"`
	}
	if codecjson.Unmarshal(body, &m) != nil || m.Subject == nil {
		return ""
	}
	return m.Subject.Digest.String()
}

// serveReferrers answers the Referrers API from every manifest held by digest; the caller
// holds r.mu.
func (r *inMemoryRegistry) serveReferrers(w http.ResponseWriter, subject string) {
	if !r.referrersAPI {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	idx := ocispec.Index{MediaType: ocispec.MediaTypeImageIndex, Manifests: []ocispec.Descriptor{}}
	idx.SchemaVersion = 2
	for name, body := range r.tags {
		if !strings.HasPrefix(name, "sha256:") || manifestSubject(body) != subject {
			continue
		}
		var m ocispec.Manifest
		_ = codecjson.Unmarshal(body, &m)
		idx.Manifests = append(idx.Manifests, ocispec.Descriptor{
			MediaType: r.types[name], Digest: digest.Digest(name), Size: int64(len(body)), ArtifactType: m.ArtifactType,
		})
	}
	body, _ := codecjson.Marshal(idx)
	w.Header().Set("Content-Type", ocispec.MediaTypeImageIndex)
	_, _ = w.Write(body)
}

// serveTags answers tags/list in lexical order, after ?last= and at most pageSize per
// page, the way the distribution spec paginates.
func (r *inMemoryRegistry) serveTags(w http.ResponseWriter, req *http.Request) {
	var all []string
	for name := range r.tags {
		if !strings.Contains(name, ":") {
			all = append(all, name)
		}
	}
	slices.Sort(all)
	if last := req.URL.Query().Get("last"); last != "" {
		all = all[slices.Index(all, last)+1:]
	}
	page := all
	if r.pageSize > 0 && len(all) > r.pageSize {
		page = all[:r.pageSize]
		w.Header().Set("Link", fmt.Sprintf(`<%s?n=%d&last=%s>; rel="next"`, req.URL.Path, r.pageSize, page[len(page)-1]))
	}
	if r.link != "" {
		w.Header().Set("Link", r.link)
	}
	body, _ := codecjson.Marshal(map[string]any{"name": "team/graph", "tags": page})
	_, _ = w.Write(body)
}

const testArtifactType = "application/vnd.magus.test.v1+json"

func testArtifact(blobs ...Blob) Artifact {
	return Artifact{ArtifactType: testArtifactType, Blobs: blobs}
}

// TestPushAndFetchLayersByTitle is the whole point of the multi-layer shape: a reader
// names one layer and gets that layer's bytes, without reading the others.
func TestPushAndFetchLayersByTitle(t *testing.T) {
	reg := newInMemoryRegistry(t)
	c := reg.client()
	ref := reg.ref("team/graph", "latest")

	index := []byte(`{"schema_version":1}`)
	shard := []byte(`{"name":"docs","nodes":[]}`)
	pushed, err := c.PushArtifact(t.Context(), ref.repository(), testArtifact(
		Blob{Title: "manifest.json", MediaType: "application/json", Data: index},
		Blob{Title: "fp-docs", MediaType: "application/json", Data: shard},
	), ref.Tag)
	require.NoError(t, err)

	art, err := c.GetArtifact(t.Context(), ref, testArtifactType)
	require.NoError(t, err)
	assert.Equal(t, pushed, digest.FromBytes(art.Raw), "Push returns the digest of the manifest a pull reads")

	// The same manifest, addressed by the digest Push returned.
	pinned := ref
	pinned.Tag, pinned.Digest = "", pushed
	art, err = c.GetArtifact(t.Context(), pinned, testArtifactType)
	require.NoError(t, err)
	require.Len(t, art.Manifest.Layers, 2)
	assert.Equal(t, "manifest.json", art.Manifest.Layers[0].Annotations[ocispec.AnnotationTitle],
		"the title annotation is what a puller addresses a layer by")

	got, err := art.Layer(t.Context(), "fp-docs")
	require.NoError(t, err)
	assert.Equal(t, shard, got)

	_, err = art.Layer(t.Context(), "fp-absent")
	assert.ErrorIs(t, err, ErrNoBlob, "an absent title is a miss, distinguishable from a transport failure")
}

// TestArtifactRefusesAWrongArtifactType pins the check that stops a tag someone else's
// tooling wrote to from yielding bytes that merely parse as JSON.
func TestArtifactRefusesAWrongArtifactType(t *testing.T) {
	reg := newInMemoryRegistry(t)
	c := reg.client()
	ref := reg.ref("team/graph", "latest")
	_, err := c.PushArtifact(t.Context(), ref.repository(), testArtifact(
		Blob{Title: "only", MediaType: "application/json", Data: []byte(`{}`)}), ref.Tag)
	require.NoError(t, err)

	_, err = c.GetArtifact(t.Context(), ref, "application/vnd.someone-else.v1+json")
	require.Error(t, err)
	assert.Contains(t, err.Error(), testArtifactType)
}

// TestBlobRefusesContentTheManifestDoesNotDescribe covers the two bounds a layer fetch
// carries: the digest the manifest named, and the size it declared.
func TestBlobRefusesContentTheManifestDoesNotDescribe(t *testing.T) {
	reg := newInMemoryRegistry(t)
	c := reg.client()
	ref := reg.ref("team/graph", "latest")
	payload := []byte(`{"nodes":[]}`)
	_, err := c.PushArtifact(t.Context(), ref.repository(), testArtifact(
		Blob{Title: "shard", MediaType: "application/json", Data: payload}), ref.Tag)
	require.NoError(t, err)

	art, err := c.GetArtifact(t.Context(), ref, testArtifactType)
	require.NoError(t, err)

	reg.mu.Lock()
	reg.blobs[digest.FromBytes(payload).String()] = []byte(`{"nodes":{}}`) // same LENGTH, different bytes
	reg.mu.Unlock()

	_, err = art.Layer(t.Context(), "shard")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not match the digest",
		"same-length corruption must be caught by the digest, since the size bound cannot see it")

	reg.mu.Lock()
	reg.blobs[digest.FromBytes(payload).String()] = append(payload, ' ')
	reg.mu.Unlock()

	_, err = art.Layer(t.Context(), "shard")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "its descriptor declares",
		"an overlong body must be named as a size mismatch, not blamed on the digest")
}

// TestPushRefusesAnEmptyArtifact keeps a manifest with no layers off a registry: it is
// not a valid artifact, and the failure it causes surfaces on the puller's machine.
func TestPushRefusesAnEmptyArtifact(t *testing.T) {
	reg := newInMemoryRegistry(t)
	_, err := reg.client().PushArtifact(t.Context(), reg.ref("team/graph", ""), testArtifact(), "latest")
	assert.Error(t, err)
}

// TestPinnedPullRefusesAnotherManifest pins the check that makes a digest reference mean
// something: the registry answering with a different manifest is refused before decode.
func TestPinnedPullRefusesAnotherManifest(t *testing.T) {
	reg := newInMemoryRegistry(t)
	c := reg.client()
	ref := reg.ref("team/graph", "latest")
	pushed, err := c.PushArtifact(t.Context(), ref.repository(), testArtifact(
		Blob{Title: "only", MediaType: "application/json", Data: []byte(`{}`)}), ref.Tag)
	require.NoError(t, err)

	reg.mu.Lock()
	reg.tags[pushed.String()] = []byte(`{"schemaVersion":2}`)
	reg.mu.Unlock()
	pinned := ref
	pinned.Tag, pinned.Digest = "", pushed
	_, err = c.GetArtifact(t.Context(), pinned, "")
	require.ErrorIs(t, err, ErrManifestDigest)
}

func TestParseReferenceDigest(t *testing.T) {
	d := digest.FromBytes([]byte("m"))
	ref, err := ParseReference("ghcr.io/egladman/magus/spells/cursor@" + d.String())
	require.NoError(t, err)
	assert.Equal(t, Reference{Registry: "ghcr.io", Repository: "egladman/magus/spells/cursor", Digest: d}, ref)
	assert.Equal(t, "ghcr.io/egladman/magus/spells/cursor@"+d.String(), ref.String())

	both, err := ParseReference("localhost:5000/team/spell:v1@" + d.String())
	require.NoError(t, err)
	assert.Equal(t, Reference{Registry: "localhost:5000", Repository: "team/spell", Tag: "v1", Digest: d}, both)

	_, err = ParseReference("ghcr.io/team/spell@sha256:abc")
	assert.Error(t, err, "a truncated digest names nothing")

	_, err = ParseReference("ghcr.io/team/spell:@" + d.String())
	assert.Error(t, err, "an empty tag is a typo, not an absent one")
}

// A tag in the reference would be a second way to say a tag, and a digest names what the
// push returns, so PushArtifact takes the repository alone.
func TestPushArtifactRefusesAReferenceWithATagOrDigest(t *testing.T) {
	reg := newInMemoryRegistry(t)
	a := testArtifact(Blob{Title: "only", MediaType: "application/json", Data: []byte(`{}`)})
	_, err := reg.client().PushArtifact(t.Context(), reg.ref("team/graph", "latest"), a)
	require.ErrorContains(t, err, "name the repository alone")

	pinned := reg.ref("team/graph", "")
	pinned.Digest = digest.FromBytes([]byte("m"))
	_, err = reg.client().PushArtifact(t.Context(), pinned, a)
	require.ErrorContains(t, err, "name the repository alone")
	assert.Zero(t, reg.requestCount(), "refused before any request")
}

func TestParseRepository(t *testing.T) {
	ref, err := ParseRepository("localhost:5000/team/spells/x")
	require.NoError(t, err)
	assert.Equal(t, Reference{Registry: "localhost:5000", Repository: "team/spells/x"}, ref)

	for _, bad := range []string{
		"ghcr.io/team/x:v1",
		"ghcr.io/team/x@" + digest.FromBytes([]byte("m")).String(),
		"team/x",
	} {
		_, err := ParseRepository(bad)
		assert.Error(t, err, "%q must not parse as a repository", bad)
	}
}

// One upload per blob however many tags a push writes: each extra tag is a manifest PUT
// of the same bytes, so every tag serves the digest Push returned.
func TestPushWritesEveryTagFromOneUpload(t *testing.T) {
	reg := newInMemoryRegistry(t)
	c := reg.client()
	content := testArtifact(Blob{Title: "only", MediaType: "application/json", Data: []byte(`{"a":1}`)})

	pushed, err := c.PushArtifact(t.Context(), reg.ref("team/graph", ""), content, "latest", "v1", "stable")
	require.NoError(t, err)
	m, err := content.Manifest()
	require.NoError(t, err)
	assert.Equal(t, m.Digest, pushed, "PushArtifact returns the digest Manifest computes offline")

	reg.mu.Lock()
	defer reg.mu.Unlock()
	assert.Equal(t, 2, reg.uploads, "the config blob and the one layer, once each")
	assert.Equal(t, map[string][]byte{"v1": m.Body, "latest": m.Body, "stable": m.Body, pushed.String(): m.Body}, reg.tags)
}

func TestPushValidatesEveryTagBeforeUploading(t *testing.T) {
	reg := newInMemoryRegistry(t)
	_, err := reg.client().PushArtifact(t.Context(), reg.ref("team/graph", ""),
		testArtifact(Blob{Title: "only", MediaType: "application/json", Data: []byte(`{}`)}), "not/a/tag")
	require.ErrorContains(t, err, `tag "not/a/tag"`)
	reg.mu.Lock()
	defer reg.mu.Unlock()
	assert.Equal(t, 0, reg.uploads)
	assert.Empty(t, reg.tags)
}

// Annotations land in the manifest itself, and key order cannot move the digest.
func TestArtifactManifestCarriesAnnotations(t *testing.T) {
	blob := Blob{Title: "only", MediaType: "application/json", Data: []byte(`{}`)}
	a := Artifact{ArtifactType: testArtifactType, Blobs: []Blob{blob},
		Annotations: map[string]string{ocispec.AnnotationRevision: "abc", ocispec.AnnotationCreated: "2026-01-02T03:04:05Z"}}
	b := a
	b.Annotations = map[string]string{ocispec.AnnotationCreated: "2026-01-02T03:04:05Z", ocispec.AnnotationRevision: "abc"}

	rawA, err := a.Manifest()
	require.NoError(t, err)
	rawB, err := b.Manifest()
	require.NoError(t, err)
	assert.Equal(t, rawA, rawB)
	assert.Equal(t, ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromBytes(rawA.Body), Size: int64(len(rawA.Body))}, rawA.Descriptor)

	var m ocispec.Manifest
	require.NoError(t, codecjson.Unmarshal(rawA.Body, &m))
	assert.Equal(t, a.Annotations, m.Annotations)

	_, err = Artifact{ArtifactType: testArtifactType}.Manifest()
	assert.ErrorContains(t, err, "no blobs")
}

func TestTagsFollowsLinkPagination(t *testing.T) {
	reg := newInMemoryRegistry(t)
	c := reg.client()
	_, err := c.PushArtifact(t.Context(), reg.ref("team/graph", ""),
		testArtifact(Blob{Title: "only", MediaType: "application/json", Data: []byte(`{}`)}), "v1", "v2", "v3", "latest", "v4")
	require.NoError(t, err)
	reg.mu.Lock()
	reg.pageSize = 2
	reg.mu.Unlock()

	tags, err := c.Tags(t.Context(), reg.ref("team/graph", ""))
	require.NoError(t, err)
	assert.Equal(t, []string{"latest", "v1", "v2", "v3", "v4"}, tags)
}

// The next page is fetched with this repository's bearer token, so a Link naming
// another host would hand the token to it.
func TestTagsRefusesACrossOriginNextPage(t *testing.T) {
	reg := newInMemoryRegistry(t)
	c := reg.client()
	reg.mu.Lock()
	reg.link = `<https://elsewhere.example/v2/team/graph/tags/list?last=v1>; rel="next"`
	reg.mu.Unlock()
	_, err := c.Tags(t.Context(), reg.ref("team/graph", ""))
	require.ErrorContains(t, err, "another origin")
}

// Credentials reach the token endpoint on a pull as well as a push, and an anonymous
// client sends none. One client asks once per scope: the Tags call reuses the pull token.
func TestTokenCarriesCredentialsOnPull(t *testing.T) {
	reg := newInMemoryRegistry(t)
	_, err := reg.client().PushArtifact(t.Context(), reg.ref("team/graph", ""),
		testArtifact(Blob{Title: "only", MediaType: "application/json", Data: []byte(`{}`)}), "v1")
	require.NoError(t, err)

	authed := reg.client()
	authed.Credentials = Credentials{Username: "bot", Password: secrets.New("s3cret-token")}
	_, err = authed.GetArtifact(t.Context(), reg.ref("team/graph", "v1"), testArtifactType)
	require.NoError(t, err)
	_, err = authed.Tags(t.Context(), reg.ref("team/graph", ""))
	require.NoError(t, err)

	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("bot:s3cret-token"))
	reg.mu.Lock()
	defer reg.mu.Unlock()
	assert.Equal(t, []string{"", basic}, reg.tokenAuth)
	assert.Equal(t, 2, reg.pings, "one challenge per client")
}

func TestParseChallenge(t *testing.T) {
	scheme, params := parseChallenge(`Bearer realm="https://auth.example/token?a=1,b=2",service="reg.example", scope="repository:team/x:pull,push",note="say \"hi\""`)
	assert.Equal(t, "Bearer", scheme)
	assert.Equal(t, map[string]string{
		"realm":   "https://auth.example/token?a=1,b=2",
		"service": "reg.example",
		"scope":   "repository:team/x:pull,push",
		"note":    `say "hi"`,
	}, params)

	scheme, params = parseChallenge(`Basic realm=registry`)
	assert.Equal(t, "Basic", scheme)
	assert.Equal(t, map[string]string{"realm": "registry"}, params)
}

// The realm is wherever the challenge says, on another host here, and each token is
// scoped to the repository and the actions of the call that needed it.
func TestAuthorizeFollowsARealmOnAnotherHost(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	auth := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if req.URL.Path != "/auth/issue" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		q := req.URL.Query()
		asked = append(asked, fmt.Sprintf("%s %s", q.Get("service"), q.Get("scope")))
		_, _ = fmt.Fprintf(w, `{"access_token":"tok-%s"}`, q.Get("scope"))
	}))
	t.Cleanup(auth.Close)
	reg := newInMemoryRegistry(t)
	reg.mu.Lock()
	reg.realm = auth.URL + "/auth/issue"
	reg.mu.Unlock()
	c := reg.client()

	ref := reg.ref("team/x", "v1")
	_, err := c.PushArtifact(t.Context(), ref.repository(), testArtifact(Blob{Title: "only", MediaType: "application/json", Data: []byte(`{}`)}), ref.Tag)
	require.NoError(t, err)
	for range 2 {
		_, err = c.GetArtifact(t.Context(), ref, testArtifactType)
		require.NoError(t, err)
	}

	host := reg.ref("", "").Registry
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{host + " repository:team/x:push,pull", host + " repository:team/x:pull"}, asked,
		"one token per scope; the second pull reuses the first")
	reg.mu.Lock()
	defer reg.mu.Unlock()
	assert.Equal(t, []string{
		"Bearer tok-repository:team/x:push,pull",
		"Bearer tok-repository:team/x:push,pull",
		"Bearer tok-repository:team/x:pull",
		"Bearer tok-repository:team/x:pull",
	}, reg.manifestAuth)
	assert.Empty(t, reg.tokenAuth, "the registry's own /token is never asked")
}

// A registry that answers /v2/ with only a Basic challenge gets the credentials on
// every request and no token exchange; without credentials it is refused up front.
func TestAuthorizeAnswersABasicChallenge(t *testing.T) {
	reg := newInMemoryRegistry(t)
	reg.mu.Lock()
	reg.basicOnly = true
	reg.mu.Unlock()
	c := reg.client()
	c.Credentials = Credentials{Username: "bot", Password: secrets.New("s3cret-token")}

	ref := reg.ref("team/x", "v1")
	_, err := c.PushArtifact(t.Context(), ref.repository(), testArtifact(Blob{Title: "only", MediaType: "application/json", Data: []byte(`{}`)}), ref.Tag)
	require.NoError(t, err)
	_, err = c.GetArtifact(t.Context(), ref, testArtifactType)
	require.NoError(t, err)

	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("bot:s3cret-token"))
	reg.mu.Lock()
	assert.Equal(t, []string{basic, basic, basic}, reg.manifestAuth)
	assert.Empty(t, reg.tokenAuth)
	reg.mu.Unlock()

	_, err = reg.client().GetArtifact(t.Context(), ref, testArtifactType)
	require.ErrorContains(t, err, "asks for Basic credentials")
}

// docker.io answers /v2/ with a redirect to www.docker.com; only registry-1.docker.io
// serves the API, and an official image lives under library/.
func TestDockerHubRequestsGoToRegistry1AndABareNameIsRefused(t *testing.T) {
	for _, host := range []string{"docker.io", "index.docker.io"} {
		ref, err := ParseReference(host + "/library/alpine:3")
		require.NoError(t, err)
		assert.Equal(t, host+"/library/alpine:3", ref.String(), "the reference keeps what was written")
		assert.Equal(t, "https://registry-1.docker.io/v2/library/alpine", (&Client{}).base(ref))

		_, err = ParseReference(host + "/alpine:3")
		require.ErrorContains(t, err, host+"/library/alpine")
	}
	ghcr, err := ParseReference("ghcr.io/alpine:3")
	require.NoError(t, err, "a one-segment repository is only a Docker Hub mistake")
	assert.Equal(t, "https://ghcr.io/v2/alpine", (&Client{}).base(ghcr))
}

// distribution-spec "Error Codes": a 4XX body is {"errors":[{code,message,detail}]}.
func TestStatusErrorReadsTheSpecErrorBody(t *testing.T) {
	reg := newInMemoryRegistry(t)
	reg.intercept = func(w http.ResponseWriter, req *http.Request) bool {
		if !strings.Contains(req.URL.Path, "/blobs/") {
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"errors":[{"code":"BLOB_UNKNOWN","message":"blob unknown to registry","detail":{"digest":"x"}}]}`))
		return true
	}
	err := reg.client().GetBlob(t.Context(), reg.repository(), blobDescriptor([]byte("absent")), new(bytes.Buffer))
	require.ErrorIs(t, err, ErrNotFound)
	var status *StatusError
	require.ErrorAs(t, err, &status)
	require.Len(t, status.Errors, 1)
	assert.Equal(t, "BLOB_UNKNOWN", status.Errors[0].Code)
	assert.JSONEq(t, `{"digest":"x"}`, string(status.Errors[0].Detail))
	assert.Empty(t, status.Body)
	assert.ErrorContains(t, err, "BLOB_UNKNOWN: blob unknown to registry")
}

func TestForbiddenIsDeniedNotUnauthorized(t *testing.T) {
	reg := newInMemoryRegistry(t)
	reg.intercept = func(w http.ResponseWriter, req *http.Request) bool {
		if !strings.Contains(req.URL.Path, "/blobs/") {
			return false
		}
		w.WriteHeader(http.StatusForbidden)
		return true
	}
	err := reg.client().GetBlob(t.Context(), reg.repository(), blobDescriptor([]byte("x")), new(bytes.Buffer))
	require.ErrorIs(t, err, ErrDenied)
	assert.False(t, errors.Is(err, ErrUnauthorized))
}

func TestTooManyRequestsWaitsOutAShortRetryAfter(t *testing.T) {
	reg := newInMemoryRegistry(t)
	payload := []byte("rate limited")
	reg.blobs[blobDescriptor(payload).Digest.String()] = payload
	limited := 0
	reg.intercept = func(w http.ResponseWriter, req *http.Request) bool {
		if !strings.Contains(req.URL.Path, "/blobs/") || limited == 2 {
			return false
		}
		limited++
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusTooManyRequests)
		return true
	}
	var got bytes.Buffer
	require.NoError(t, reg.client().GetBlob(t.Context(), reg.repository(), blobDescriptor(payload), &got))
	assert.Equal(t, payload, got.Bytes())
	assert.Equal(t, 2, limited)
}

func TestTooManyRequestsWithALongRetryAfterFailsAtOnce(t *testing.T) {
	reg := newInMemoryRegistry(t)
	reg.intercept = func(w http.ResponseWriter, req *http.Request) bool {
		if !strings.Contains(req.URL.Path, "/blobs/") {
			return false
		}
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"errors":[{"code":"TOOMANYREQUESTS","message":"pull rate limit"}]}`))
		return true
	}
	err := reg.client().GetBlob(t.Context(), reg.repository(), blobDescriptor([]byte("x")), new(bytes.Buffer))
	require.ErrorIs(t, err, ErrTooManyRequests)
	assert.ErrorContains(t, err, "TOOMANYREQUESTS: pull rate limit; retry after 3600")
}

// distribution-spec "Warnings": clients SHOULD report `Warning: 299 - "..."` headers.
func TestRegistryWarningIsLogged(t *testing.T) {
	logged := &capturedLog{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(logged, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	reg := newInMemoryRegistry(t)
	payload := []byte("warned")
	reg.blobs[blobDescriptor(payload).Digest.String()] = payload
	reg.intercept = func(w http.ResponseWriter, req *http.Request) bool {
		w.Header().Add("Warning", `299 - "this repository is deprecated"`)
		w.Header().Add("Warning", `199 - "not a registry warning"`)
		return false
	}
	require.NoError(t, reg.client().GetBlob(t.Context(), reg.repository(), blobDescriptor(payload), new(bytes.Buffer)))

	logged.mu.Lock()
	defer logged.mu.Unlock()
	assert.Contains(t, logged.buf.String(), `"warning":"this repository is deprecated"`)
	assert.NotContains(t, logged.buf.String(), "not a registry warning")
}
