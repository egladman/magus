package oci

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	codecjson "github.com/egladman/magus/libs/codec/json"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

const (
	mediaTypeDockerManifest     = "application/vnd.docker.distribution.manifest.v2+json"
	mediaTypeDockerManifestList = "application/vnd.docker.distribution.manifest.list.v2+json"
)

// manifestMediaTypes are the manifest and index types Manifest accepts and PutManifest
// may send.
var manifestMediaTypes = []string{
	ocispec.MediaTypeImageManifest,
	ocispec.MediaTypeImageIndex,
	mediaTypeDockerManifest,
	mediaTypeDockerManifestList,
}

// RawManifest is a manifest or index exactly as a registry served it. Descriptor carries
// the media type, the digest the bytes hash to, and their length.
type RawManifest struct {
	ocispec.Descriptor
	Body []byte
}

// GetManifest fetches the manifest or index ref pins. ref must carry a digest: the body
// is verified against it before it is returned, and a tag could name a different one
// tomorrow. The media type is the Content-Type the registry sent, which must agree with
// the body's own mediaType field when it has one. Resolve reads a tag.
func (c *Client) GetManifest(ctx context.Context, ref Reference) (RawManifest, error) {
	if ref.Digest == "" {
		return RawManifest{}, fmt.Errorf("oci: get %s: name a digest, a tag can move", ref)
	}
	// Validated before FromBytes, which panics on an algorithm this build cannot hash.
	if err := ref.Digest.Validate(); err != nil {
		return RawManifest{}, fmt.Errorf("oci: %s: %w", ref, err)
	}
	return c.getManifest(ctx, ref, ref.Digest.String())
}

// Resolve fetches the manifest or index ref's tag names today and returns it with the
// digest its bytes hash to. A ref that also pins a digest is verified against it, as
// GetManifest does. The answer is only as stable as the tag, so a caller that needs the
// same bytes tomorrow keeps the returned digest, not the tag.
func (c *Client) Resolve(ctx context.Context, ref Reference) (RawManifest, error) {
	if ref.Digest != "" {
		return c.GetManifest(ctx, ref)
	}
	if ref.Tag == "" {
		return RawManifest{}, fmt.Errorf("oci: resolve %s: name a tag or a digest", ref)
	}
	return c.getManifest(ctx, ref, ref.Tag)
}

func (c *Client) getManifest(ctx context.Context, ref Reference, reference string) (RawManifest, error) {
	resp, err := c.send(ctx, ref, "pull", func(auth string) (*http.Request, error) {
		req, err := c.newGetRequest(ctx, ref, auth, "/manifests/"+reference)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", strings.Join(manifestMediaTypes, ", "))
		return req, nil
	})
	if err != nil {
		return RawManifest{}, fmt.Errorf("get %s: %w", ref, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return RawManifest{}, fmt.Errorf("oci: get %s: %w", ref, statusError(resp))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, registryReplyLimit+1))
	if err != nil {
		return RawManifest{}, fmt.Errorf("oci: get %s: %w", ref, err)
	}
	if len(body) > registryReplyLimit {
		return RawManifest{}, fmt.Errorf("oci: get %s: the manifest is over %d bytes", ref, registryReplyLimit)
	}
	got := digest.FromBytes(body)
	if ref.Digest != "" {
		got = ref.Digest.Algorithm().FromBytes(body)
		if got != ref.Digest {
			return RawManifest{}, fmt.Errorf("%s served %s: %w", ref, got, ErrManifestDigest)
		}
	}
	mediaType, err := manifestMediaType(resp.Header.Get("Content-Type"), body)
	if err != nil {
		return RawManifest{}, fmt.Errorf("get %s: %w", ref, err)
	}
	return RawManifest{
		Descriptor: ocispec.Descriptor{MediaType: mediaType, Digest: got, Size: int64(len(body))},
		Body:       body,
	}, nil
}

func manifestMediaType(contentType string, body []byte) (string, error) {
	var header string
	if contentType != "" {
		parsed, _, err := mime.ParseMediaType(contentType)
		if err != nil {
			return "", fmt.Errorf("unusable Content-Type %q: %w", contentType, err)
		}
		header = parsed
	}
	var inBody struct {
		MediaType string `json:"mediaType"`
	}
	if err := codecjson.Unmarshal(body, &inBody); err != nil {
		return "", fmt.Errorf("decode manifest: %w", err)
	}
	switch {
	case header != "" && inBody.MediaType != "" && header != inBody.MediaType:
		return "", fmt.Errorf("Content-Type %s disagrees with the manifest's mediaType %s", header, inBody.MediaType)
	case header == "":
		header = inBody.MediaType
	}
	if !slices.Contains(manifestMediaTypes, header) {
		return "", fmt.Errorf("media type %q is not a manifest or index", header)
	}
	return header, nil
}

// GetBlob streams the blob d names from repo's repository into w; repo's tag and
// digest are ignored. It reads at most d.Size bytes and fails if the stream is shorter,
// longer, or does not hash to d.Digest (ErrBlobDigest). w may already hold a prefix of
// the blob when it fails, so a caller writes to a place it can discard.
func (c *Client) GetBlob(ctx context.Context, repo Reference, d ocispec.Descriptor, w io.Writer) error {
	repo = repo.repository()
	vr, err := newVerifyReader(nil, d)
	if err != nil {
		return fmt.Errorf("get %s blob: %w", repo, err)
	}
	resp, err := c.send(ctx, repo, "pull", func(auth string) (*http.Request, error) {
		return c.newGetRequest(ctx, repo, auth, "/blobs/"+d.Digest.String())
	})
	if err != nil {
		return fmt.Errorf("get %s blob: %w", repo, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("oci: get %s blob: %w", repo, statusError(resp))
	}
	vr.r = resp.Body
	if _, err := io.Copy(w, vr); err != nil {
		return fmt.Errorf("oci: get %s blob %s: %w", repo, d.Digest, err)
	}
	return nil
}

// PushBlob uploads the blob d names, read from r, to repo's repository, and does nothing
// when the registry already holds it: r is read only when the upload runs, so an unchanged
// blob costs one HEAD and no hashing. The stream must be d.Size bytes hashing to d.Digest:
// otherwise the request is aborted, so the registry never receives a complete blob that is
// not the one named.
func (c *Client) PushBlob(ctx context.Context, repo Reference, d ocispec.Descriptor, r io.Reader) error {
	return c.pushBlob(ctx, repo.repository(), d, r)
}

// MountBlob makes the blob d names, which from's repository holds, part of repo's
// repository without sending it, the distribution spec's cross-repository mount. A
// registry that declines answers with an upload session, and the blob is uploaded from r
// as PushBlob would; r is not read when the mount succeeds. repo and from must be on one
// registry, and the credentials need pull on from as well as push on repo.
func (c *Client) MountBlob(ctx context.Context, repo, from Reference, d ocispec.Descriptor, r io.Reader) error {
	repo, from = repo.repository(), from.repository()
	if repo.endpoint() != from.endpoint() {
		return fmt.Errorf("oci: mount %s from %s: a mount stays on one registry", repo, from)
	}
	vr, err := checkSource(repo, d, r)
	if err != nil {
		return err
	}
	scope := fmt.Sprintf("%s %s", repo.scope("push,pull"), from.scope("pull"))
	mount := url.Values{"mount": {d.Digest.String()}, "from": {from.Repository}}
	upload, err := c.startUpload(ctx, repo, scope, mount)
	if err != nil || upload.mounted {
		return err
	}
	return c.sendBlob(ctx, repo, scope, upload, d, vr)
}

// pushBlob is the upload the v2 API defines: ask for a session, then send the bytes and
// close it with the digest. A blob the registry already holds is skipped, which is what
// makes re-publishing an unchanged artifact nearly free.
func (c *Client) pushBlob(ctx context.Context, ref Reference, d ocispec.Descriptor, r io.Reader) error {
	vr, err := checkSource(ref, d, r)
	if err != nil {
		return err
	}
	have, err := c.blobExists(ctx, ref, "push,pull", d.Digest)
	if err != nil {
		return err
	}
	if have {
		return nil
	}
	scope := ref.scope("push,pull")
	upload, err := c.startUpload(ctx, ref, scope, nil)
	if err != nil {
		return err
	}
	return c.sendBlob(ctx, ref, scope, upload, d, vr)
}

// checkSource wraps r to verify it against d, refusing up front a source that says it
// holds another length.
func checkSource(ref Reference, d ocispec.Descriptor, r io.Reader) (*verifyReader, error) {
	vr, err := newVerifyReader(r, d)
	if err != nil {
		return nil, fmt.Errorf("upload to %s: %w", ref.Repository, err)
	}
	if n, ok := sourceLen(r); ok && n != d.Size {
		return nil, fmt.Errorf("oci: upload to %s: the source is %d bytes, %d declared", ref.Repository, n, d.Size)
	}
	return vr, nil
}

// sourceLen reports how many unread bytes r holds, for the readers that know
// (bytes.Reader, bytes.Buffer, strings.Reader).
func sourceLen(r io.Reader) (int64, bool) {
	l, ok := r.(interface{ Len() int })
	if !ok {
		return 0, false
	}
	return int64(l.Len()), true
}

// DefaultChunkSize is the ChunkSize a zero Client uses: under the 100 MB request body a
// CDN in front of a registry commonly caps.
const DefaultChunkSize = 64 << 20

// uploadSession is an open blob upload: where to send the next request, and the smallest
// chunk the registry takes (OCI-Chunk-Min-Length, 0 when it names none). mounted says the
// registry mounted the blob instead, so there is nothing to send.
type uploadSession struct {
	location *url.URL
	minChunk int64
	mounted  bool
}

// startUpload opens an upload session. With a mount query a registry may answer 201,
// the blob mounted, and the session says so.
func (c *Client) startUpload(ctx context.Context, ref Reference, scope string, query url.Values) (*uploadSession, error) {
	u := c.base(ref) + "/blobs/uploads/"
	if query != nil {
		u += "?" + query.Encode()
	}
	resp, err := c.sendScoped(ctx, ref, scope, func(auth string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
		if err != nil {
			return nil, err
		}
		setAuth(req, auth)
		return req, nil
	})
	if err != nil {
		return nil, fmt.Errorf("start upload to %s: %w", ref.Repository, err)
	}
	// Closed AFTER the status check, not before: statusError reads the body for whatever
	// the registry said, and closing first discards the explanation of the very first
	// error a misconfigured push hits.
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusCreated && query != nil:
		return &uploadSession{mounted: true}, nil
	case resp.StatusCode != http.StatusAccepted:
		return nil, fmt.Errorf("oci: start upload to %s: %w", ref.Repository, statusError(resp))
	}
	location, err := uploadLocation(ref, resp)
	if err != nil {
		return nil, err
	}
	session := &uploadSession{location: location}
	if h := resp.Header.Get("OCI-Chunk-Min-Length"); h != "" {
		if session.minChunk, err = strconv.ParseInt(h, 10, 64); err != nil || session.minChunk < 0 {
			return nil, fmt.Errorf("oci: start upload to %s: unusable OCI-Chunk-Min-Length %q", ref.Repository, h)
		}
	}
	return session, nil
}

// uploadLocation reads the Location of an upload response, which may be absolute or
// registry-relative and may already carry a query.
func uploadLocation(ref Reference, resp *http.Response) (*url.URL, error) {
	location := resp.Header.Get("Location")
	if location == "" {
		return nil, fmt.Errorf("oci: upload to %s: the registry returned no upload location", ref.Repository)
	}
	upload, err := url.Parse(location)
	if err != nil {
		return nil, fmt.Errorf("oci: upload location %q: %w", location, err)
	}
	if !upload.IsAbs() {
		upload.Scheme, upload.Host = "https", ref.endpoint()
	}
	if upload.Scheme != "https" {
		return nil, fmt.Errorf("oci: upload to %s: the registry named a %s upload location, which would send the blob unprotected", ref.Repository, upload.Scheme)
	}
	return upload, nil
}

// sendBlob sends the verified bytes to the session startUpload opened: in one PUT when
// they fit in a chunk, else in PATCH chunks closed by a PUT.
func (c *Client) sendBlob(ctx context.Context, ref Reference, scope string, s *uploadSession, d ocispec.Descriptor, vr *verifyReader) error {
	chunk := c.ChunkSize
	if chunk <= 0 {
		chunk = DefaultChunkSize
	}
	chunk = max(chunk, s.minChunk)
	if d.Size > chunk {
		return c.sendChunks(ctx, ref, scope, s.location, chunk, d, vr)
	}
	done, err := c.uploadRequest(ctx, ref, scope, http.MethodPut, withDigest(s.location, d.Digest), vr, d.Size, "")
	if err != nil {
		return fmt.Errorf("upload %s: %w", d.Digest, err)
	}
	defer done.Body.Close()
	if done.StatusCode != http.StatusCreated {
		return fmt.Errorf("oci: upload %s: %w", d.Digest, statusError(done))
	}
	// The transport sends only ContentLength bytes, so a source with more has not been
	// read to its end yet. The registry holds the declared prefix, which hashes to d.
	if _, err := vr.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		return fmt.Errorf("upload %s: %w", d.Digest, err)
	}
	return nil
}

// sendChunks is the distribution spec's chunked upload. The source is read through vr
// one chunk at a time, and checked against d before the closing PUT, so the registry never
// completes a blob that is not the one named.
func (c *Client) sendChunks(ctx context.Context, ref Reference, scope string, location *url.URL, chunk int64, d ocispec.Descriptor, vr *verifyReader) error {
	buf := make([]byte, chunk)
	for offset := int64(0); offset < d.Size; {
		n := min(chunk, d.Size-offset)
		if _, err := io.ReadFull(vr, buf[:n]); err != nil {
			return fmt.Errorf("upload %s: %w", d.Digest, err)
		}
		next, err := c.patchChunk(ctx, ref, scope, location, buf[:n], offset)
		if err != nil {
			return fmt.Errorf("upload %s: %w", d.Digest, err)
		}
		location, offset = next, offset+n
	}
	if _, err := vr.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		return fmt.Errorf("upload %s: %w", d.Digest, err)
	}
	done, err := c.uploadRequest(ctx, ref, scope, http.MethodPut, withDigest(location, d.Digest), http.NoBody, 0, "")
	if err != nil {
		return fmt.Errorf("upload %s: %w", d.Digest, err)
	}
	defer done.Body.Close()
	if done.StatusCode != http.StatusCreated {
		return fmt.Errorf("oci: upload %s: %w", d.Digest, statusError(done))
	}
	return nil
}

// patchChunk sends data as the bytes from offset and returns the location of the next
// request. A 416 means the registry holds another length than offset: it is asked how
// much, and the rest of this chunk is sent once more from there.
func (c *Client) patchChunk(ctx context.Context, ref Reference, scope string, location *url.URL, data []byte, offset int64) (*url.URL, error) {
	for resent := false; ; resent = true {
		rng := fmt.Sprintf("%d-%d", offset, offset+int64(len(data))-1)
		resp, err := c.uploadRequest(ctx, ref, scope, http.MethodPatch, location, bytes.NewReader(data), int64(len(data)), rng)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && !resent {
			resp.Body.Close()
			held, at, err := c.uploadProgress(ctx, ref, scope, location)
			if err != nil {
				return nil, err
			}
			if held < offset || held > offset+int64(len(data)) {
				return nil, fmt.Errorf("oci: the registry holds %d bytes of the upload, and this chunk covers %s", held, rng)
			}
			data, offset, location = data[held-offset:], held, at
			if len(data) == 0 {
				return location, nil
			}
			continue
		}
		return chunkAccepted(ref, resp, rng)
	}
}

func chunkAccepted(ref Reference, resp *http.Response, rng string) (*url.URL, error) {
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		return nil, fmt.Errorf("oci: chunk %s: %w", rng, statusError(resp))
	}
	return uploadLocation(ref, resp)
}

// uploadProgress asks how many bytes of the upload at location the registry holds, and
// where to send the next chunk.
func (c *Client) uploadProgress(ctx context.Context, ref Reference, scope string, location *url.URL) (int64, *url.URL, error) {
	resp, err := c.uploadRequest(ctx, ref, scope, http.MethodGet, location, http.NoBody, 0, "")
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return 0, nil, fmt.Errorf("oci: upload status: %w", statusError(resp))
	}
	_, last, ok := strings.Cut(resp.Header.Get("Range"), "-")
	end, err := strconv.ParseInt(last, 10, 64)
	if !ok || err != nil {
		return 0, nil, fmt.Errorf("oci: upload status: unusable Range %q", resp.Header.Get("Range"))
	}
	at, err := uploadLocation(ref, resp)
	if err != nil {
		return 0, nil, err
	}
	return end + 1, at, nil
}

// uploadRequest sends one request of an upload session. Credentials go only to the
// registry itself; another host named by Location is holding the upload on its behalf
// and gets a signed URL, not a login.
func (c *Client) uploadRequest(ctx context.Context, ref Reference, scope, method string, u *url.URL, body io.Reader, length int64, contentRange string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if u.Host == ref.endpoint() {
		auth, err := c.authorize(ctx, ref, scope)
		if err != nil {
			return nil, err
		}
		setAuth(req, auth)
	}
	if method != http.MethodGet {
		req.Header.Set("Content-Type", "application/octet-stream")
		req.ContentLength = length
	}
	if contentRange != "" {
		req.Header.Set("Content-Range", contentRange)
	}
	return c.do(req)
}

// withDigest is location with the digest query that closes an upload.
func withDigest(location *url.URL, d digest.Digest) *url.URL {
	u := *location
	q := u.Query()
	q.Set("digest", d.String())
	u.RawQuery = q.Encode()
	return &u
}

// PushManifest pushes m.Body to repo's repository by its digest, then under each of
// tags, and returns the digest the registry confirmed. A registry that sends a
// Docker-Content-Digest naming anything but the body's digest is an error. With no tags
// the manifest is addressable by digest only. m's media type is sent as is. A referrer
// (a manifest with a subject) whose PUT answers without OCI-Subject is also added to
// the subject's fallback tag index, since that registry has no Referrers API.
func (c *Client) PushManifest(ctx context.Context, repo Reference, m RawManifest, tags ...string) (digest.Digest, error) {
	repo = repo.repository()
	if m.MediaType == "" {
		return "", fmt.Errorf("oci: push to %s: the manifest has no media type", repo)
	}
	for _, t := range tags {
		if err := ValidateTag(t); err != nil {
			return "", fmt.Errorf("push to %s: %w", repo, err)
		}
	}
	confirmed, subjectSeen, err := c.putManifest(ctx, repo, digest.FromBytes(m.Body).String(), m.MediaType, m.Body)
	if err != nil {
		return "", err
	}
	for i, t := range tags {
		if slices.Contains(tags[:i], t) {
			continue
		}
		got, _, err := c.putManifest(ctx, repo, t, m.MediaType, m.Body)
		if err != nil {
			return "", err
		}
		if got != confirmed {
			return "", fmt.Errorf("oci: tag %s:%s: the registry confirmed %s after confirming %s", repo, t, got, confirmed)
		}
	}
	if !subjectSeen {
		if err := c.addToReferrersTag(ctx, repo, m, confirmed); err != nil {
			return "", fmt.Errorf("update the referrers tag of %s: %w", repo, err)
		}
	}
	return confirmed, nil
}

// verifyReader passes r through while hashing it. The read that reaches want bytes fails
// unless they hash to the digest. The end of the stream fails unless exactly want bytes
// arrived.
type verifyReader struct {
	r        io.Reader
	verifier digest.Verifier
	want     int64
	read     int64
}

func newVerifyReader(r io.Reader, d ocispec.Descriptor) (*verifyReader, error) {
	// Validated before Verifier, which panics on an algorithm this build cannot hash.
	if err := d.Digest.Validate(); err != nil {
		return nil, fmt.Errorf("unusable digest %q: %w", d.Digest, err)
	}
	if d.Size < 0 {
		return nil, fmt.Errorf("negative size %d for %s", d.Size, d.Digest)
	}
	return &verifyReader{r: r, verifier: d.Digest.Verifier(), want: d.Size}, nil
}

func (v *verifyReader) Read(p []byte) (int, error) {
	// One byte past the declared size, so an overlong stream is caught here rather than
	// read to its end.
	if left := v.want + 1 - v.read; int64(len(p)) > left {
		p = p[:left]
	}
	n, err := v.r.Read(p)
	v.read += int64(n)
	_, _ = v.verifier.Write(p[:n])
	if v.read > v.want {
		return n, fmt.Errorf("the blob is longer than the %d bytes declared", v.want)
	}
	// net/http sends ContentLength bytes before it reads on to EOF. Withholding the last
	// bytes keeps a wrong blob from the registry, whose refusal would race this error.
	if v.read == v.want && !v.verifier.Verified() {
		return 0, ErrBlobDigest
	}
	if errors.Is(err, io.EOF) && v.read != v.want {
		return n, fmt.Errorf("the blob is %d bytes, %d declared", v.read, v.want)
	}
	return n, err
}
