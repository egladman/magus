package container

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	digest "github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/image"
	containertypes "github.com/egladman/magus/types/container"
	imagetypes "github.com/egladman/magus/types/image"
)

// maxLayers is the most layers a layout may hold: Docker's layer store refuses more.
const maxLayers = 125

// LayerOptions is what [Layer] reads besides the call and its two layouts.
type LayerOptions struct {
	// Workspace is the absolute workspace root each mount's Source resolves against.
	Workspace string
	// Update is the update charm: an egress layer the store holds runs again.
	Update bool
	// Offline refuses a miss on an egress layer, and serves a hit.
	Offline bool
	// Out receives the hit or miss line, the bytes sent, and the process's output.
	// Nil discards them.
	Out io.Writer
}

// Layer runs call's process over the layout at from and writes a layout at to with one
// more layer: the paths it changed. Only exit 0 with no mount changed keeps the layer.
// A key store holds starts no process, except an egress call under opts.Update. A
// failed run's container stays until the next run removes it.
func Layer(ctx context.Context, client *Client, store *Store, from, to string, call containertypes.Call, opts LayerOptions) (image.Manifest, error) {
	if err := checkCall(from, to, call, opts); err != nil {
		return image.Manifest{}, err
	}
	out := opts.Out
	if out == nil {
		out = io.Discard
	}
	parent, err := openParent(ctx, from)
	if err != nil {
		return image.Manifest{}, err
	}
	mounts, before, err := resolveMounts(opts.Workspace, call.Mounts)
	if err != nil {
		return image.Manifest{}, err
	}
	key := Key(digestToTypes(parent.digest), call.Process, call.Network, before, call.PersistentDirs)
	createdBy, err := image.ProcessCreatedBy("magus container.layer", call.Process.Args, slices.Sorted(maps.Keys(call.Process.Env)))
	if err != nil {
		return image.Manifest{}, fmt.Errorf("container: %w", err)
	}

	kept, hit, err := store.Get(key)
	if err != nil {
		return image.Manifest{}, err
	}
	reason := ""
	switch {
	case hit && call.Network == containertypes.NetworkEgress && opts.Update:
		hit, reason = false, ": the update charm runs an egress process again"
	case hit:
		if _, serr := os.Stat(blobFile(store, kept.Blob)); serr != nil {
			hit, reason = false, fmt.Sprintf(": the kept blob is unreadable: %v", serr)
		}
	}
	if hit {
		fmt.Fprintf(out, "container\\layer: hit %s\n", key)
		return writeLayout(ctx, parent, to, newLayer{
			blob: blobFile(store, kept.Blob),
			desc: ocispec.Descriptor{
				MediaType: ocispec.MediaTypeImageLayerGzip,
				Digest:    digest.Digest(kept.Blob.String()),
				Size:      kept.Size,
			},
			diffID:  digest.Digest(kept.DiffID.String()),
			history: ocispec.History{CreatedBy: createdBy},
		})
	}
	if call.Network == containertypes.NetworkEgress && opts.Offline {
		return image.Manifest{}, fmt.Errorf("container: layer %s: an egress process the store does not hold cannot run offline: unset MAGUS_OFFLINE to run it", key)
	}
	fmt.Fprintf(out, "container\\layer: miss %s%s\n", key, reason)

	run := call
	run.Process.Env = mergeEnv(parent.config.Config.Env, call.Process.Env)
	run.Mounts = mounts
	ran, err := runProcess(ctx, client, store, parent, run, containerName(to), createdBy, out)
	if err != nil {
		return image.Manifest{}, err
	}
	if _, after, err := resolveMounts(opts.Workspace, call.Mounts); err != nil {
		return image.Manifest{}, err
	} else if changed := changedMount(before, after); changed != "" {
		_ = os.Remove(ran.blob) // the refusal is the error; a blob left behind is only unreferenced
		return image.Manifest{}, fmt.Errorf("container: layer %s: the mount at %s changed while the process ran, so its layer is refused", key, changed)
	}
	m, err := writeLayout(ctx, parent, to, ran.newLayer)
	if err != nil {
		return image.Manifest{}, err
	}
	err = store.Put(ctx, Entry{
		Key: key, Parent: digestToTypes(parent.digest), Call: call,
		DiffID: digestToTypes(ran.diffID), Blob: digestToTypes(ran.desc.Digest), Size: ran.desc.Size,
		Duration: ran.duration, Tool: ran.tool.Name, ToolVersion: ran.tool.Version,
	})
	if err != nil {
		return image.Manifest{}, err
	}
	return m, nil
}

func checkCall(from, to string, call containertypes.Call, opts LayerOptions) error {
	if err := call.Network.Check(); err != nil {
		return err
	}
	switch {
	case from == "" || to == "":
		return errors.New("container: layer: name both layouts, from and to")
	case filepath.Clean(from) == filepath.Clean(to):
		return fmt.Errorf("container: layer: to %s is from: a layer is written to another layout", to)
	case len(call.Process.Args) == 0:
		return errors.New("container: layer: the process has no args")
	case !path.IsAbs(call.Process.Cwd):
		return fmt.Errorf("container: layer: the process cwd %q is not an absolute path: cwd is required and never read from the image", call.Process.Cwd)
	case !filepath.IsAbs(opts.Workspace):
		return fmt.Errorf("container: layer: the workspace root %q is not an absolute path", opts.Workspace)
	}
	for _, d := range call.PersistentDirs {
		if d.Name == "" || strings.ContainsAny(d.Name, "/:") || !path.IsAbs(d.Destination) {
			return fmt.Errorf("container: layer: persistent directory %q at %q: want a name with no / or : and an absolute destination", d.Name, d.Destination)
		}
	}
	return nil
}

type ranProcess struct {
	newLayer
	duration time.Duration
	tool     Version
}

// containerName names the container a call writing the layout at to runs in. A step
// keeps its to while its process changes, so the name finds what a failed run kept.
func containerName(to string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(to)))
	return "magus-layer-" + hex.EncodeToString(sum[:8])
}

func notFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound
}

// removeKept removes the container named name that a failed run kept, and its
// image. No such container is no error.
func removeKept(ctx context.Context, client *Client, name string, out io.Writer) error {
	imageID, err := client.containerImage(ctx, name)
	if notFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	if err := client.Remove(ctx, name); err != nil {
		return err
	}
	fmt.Fprintf(out, "container\\layer: removed %s, the container a failed run kept\n", name)
	return removeImage(ctx, client, imageID, out)
}

// removeImage removes the image a run loaded. An image another container still
// uses stays, and says so.
func removeImage(ctx context.Context, client *Client, imageID string, out io.Writer) error {
	err := client.RemoveImage(ctx, imageID)
	var apiErr *APIError
	switch {
	case err == nil, notFound(err):
		return nil
	case errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict:
		fmt.Fprintf(out, "container\\layer: image %s stays: %s\n", imageID, apiErr.Message)
		return nil
	default:
		return err
	}
}

// runProcess loads parent, runs call in the container name, and writes the layer of
// what it changed into store's blobs. A process that exits other than 0 writes
// nothing. A failed run keeps its container and image, and prints both.
func runProcess(ctx context.Context, client *Client, store *Store, parent parentImage, call containertypes.Call, name, createdBy string, out io.Writer) (ran ranProcess, err error) {
	ran.tool, err = client.Version(ctx)
	if err != nil {
		return ranProcess{}, err
	}
	// Before the load: the kept image may be the one about to load.
	if err := removeKept(ctx, client, name, out); err != nil {
		return ranProcess{}, err
	}
	sent, imageID, err := loadLayout(ctx, client, parent.dir)
	if err != nil {
		return ranProcess{}, err
	}
	fmt.Fprintf(out, "container\\layer: sent %d bytes of %s to the container API\n", sent, parent.dir)
	id := ""
	defer func() {
		if err != nil && id != "" {
			fmt.Fprintf(out, "container\\layer: kept the failed container %s as %s, and its image %s; the next run removes both\n", id, name, imageID)
			return
		}
		bg := context.WithoutCancel(ctx)
		if id != "" {
			err = errors.Join(err, client.Remove(bg, id))
		}
		err = errors.Join(err, removeImage(bg, client, imageID, out))
	}()
	id, err = client.Create(ctx, name, imageID, call)
	if err != nil {
		return ranProcess{}, err
	}
	start := time.Now()
	if err := client.Start(ctx, id); err != nil {
		return ranProcess{}, err
	}
	status, err := client.Wait(ctx, id)
	if err != nil {
		return ranProcess{}, err
	}
	ran.duration = time.Since(start)
	if err := copyLogs(ctx, client, id, out); err != nil {
		return ranProcess{}, err
	}
	if status != 0 {
		return ranProcess{}, fmt.Errorf("container: layer: %s exited %d, so no layer is kept", call.Process.Args[0], status)
	}
	changes, err := client.Changes(ctx, id)
	if err != nil {
		return ranProcess{}, err
	}
	changed := make([]string, 0, len(changes))
	for _, c := range changes {
		changed = append(changed, c.Path)
	}
	index, err := image.RootFSIndex(ctx, image.Layout{Path: parent.dir})
	if err != nil {
		return ranProcess{}, err
	}
	export, err := client.Export(ctx, id)
	if err != nil {
		return ranProcess{}, err
	}
	defer export.Close()
	layer, blob, err := writeBlob(ctx, store, func(w io.Writer) (image.Layer, error) {
		return image.ProcessLayer(ctx, w, index, changed, export, createdBy)
	})
	if err != nil {
		return ranProcess{}, err
	}
	for _, p := range layer.Skipped {
		fmt.Fprintf(out, "container\\layer: %s is the container API's own and is not in the layer\n", p)
	}
	ran.newLayer = newLayer{blob: blob, desc: layer.Descriptor, diffID: layer.DiffID, history: layer.History}
	return ran, nil
}

func copyLogs(ctx context.Context, client *Client, id string, out io.Writer) error {
	logs, err := client.Logs(ctx, id)
	if err != nil {
		return err
	}
	defer logs.Close()
	if _, err := io.Copy(out, logs); err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("container: logs: %w", err)
	}
	return nil
}

// parentImage is the image a process runs over: from's one platform manifest.
type parentImage struct {
	dir      string
	digest   digest.Digest
	manifest ocispec.Manifest
	config   ocispec.Image
	// configRaw keeps the members ocispec.Image does not model, so a new config changes
	// only rootfs and history.
	configRaw map[string]json.RawMessage
	platform  *ocispec.Platform
}

func openParent(ctx context.Context, dir string) (parentImage, error) {
	l, err := image.OpenLayout(ctx, dir, "")
	if err != nil {
		return parentImage{}, fmt.Errorf("container: layer: %w", err)
	}
	if l.Descriptor.MediaType != ocispec.MediaTypeImageManifest {
		return parentImage{}, fmt.Errorf("container: layer: %s opens at a %s: a process runs over one platform's image manifest", dir, l.Descriptor.MediaType)
	}
	p := parentImage{dir: dir, digest: l.Descriptor.Digest}
	if err := readBlobJSON(dir, l.Descriptor, &p.manifest); err != nil {
		return parentImage{}, err
	}
	if len(p.manifest.Layers) >= maxLayers {
		return parentImage{}, fmt.Errorf("container: layer: %s holds %d layers, the most a layout may: place what it needs onto a smaller base with image\\LayoutTree", dir, len(p.manifest.Layers))
	}
	if err := readBlobJSON(dir, p.manifest.Config, &p.config); err != nil {
		return parentImage{}, err
	}
	if err := readBlobJSON(dir, p.manifest.Config, &p.configRaw); err != nil {
		return parentImage{}, err
	}
	p.platform = &ocispec.Platform{OS: p.config.OS, Architecture: p.config.Architecture, Variant: p.config.Variant}
	return p, nil
}

func readBlobJSON(dir string, d ocispec.Descriptor, v any) error {
	raw, err := os.ReadFile(layoutBlob(dir, d.Digest))
	if err != nil {
		return fmt.Errorf("container: layer: %w", err)
	}
	if got := digest.FromBytes(raw); got != d.Digest {
		return fmt.Errorf("container: layer: blob %s in %s hashes to %s", d.Digest, dir, got)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("container: layer: blob %s in %s: %w", d.Digest, dir, err)
	}
	return nil
}

func layoutBlob(dir string, d digest.Digest) string {
	return filepath.Join(dir, "blobs", d.Algorithm().String(), d.Encoded())
}

// blobFile is where store keeps a kept layer's blob: beside layers.jsonl.
func blobFile(store *Store, d imagetypes.Digest) string {
	return filepath.Join(filepath.Dir(store.Path()), "blobs", d.Algorithm, d.Encoded)
}

func digestToTypes(d digest.Digest) imagetypes.Digest {
	return imagetypes.Digest{Algorithm: d.Algorithm().String(), Encoded: d.Encoded()}
}

// mergeEnv is the container's environment: the layout's config Env with set over it.
func mergeEnv(config []string, set map[string]string) map[string]string {
	out := make(map[string]string, len(config)+len(set))
	for _, kv := range config {
		k, v, _ := strings.Cut(kv, "=")
		out[k] = v
	}
	maps.Copy(out, set)
	return out
}

// resolveMounts answers each mount with its source made absolute under workspace, and
// each one's digest as Key holds it.
func resolveMounts(workspace string, mounts []containertypes.Mount) ([]containertypes.Mount, []MountDigest, error) {
	resolved := make([]containertypes.Mount, 0, len(mounts))
	digests := make([]MountDigest, 0, len(mounts))
	for _, m := range mounts {
		if !filepath.IsLocal(m.Source) {
			return nil, nil, fmt.Errorf("container: layer: mount source %q is not a path inside the workspace: name it relative to the workspace root", m.Source)
		}
		if !path.IsAbs(m.Destination) {
			return nil, nil, fmt.Errorf("container: layer: mount destination %q is not an absolute path", m.Destination)
		}
		abs := filepath.Join(workspace, m.Source)
		d, err := hashTree(abs)
		if err != nil {
			return nil, nil, fmt.Errorf("hashing the mount %s: %w", m.Source, err)
		}
		resolved = append(resolved, containertypes.Mount{Source: abs, Destination: m.Destination})
		digests = append(digests, MountDigest{Destination: m.Destination, Digest: digestToTypes(d)})
	}
	return resolved, digests, nil
}

// hashTree digests the directory at root: each path below it in lexical order, with its
// mode and its bytes or link target. Times and owners are not in it.
func hashTree(root string) (digest.Digest, error) {
	info, err := os.Stat(root)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", root)
	}
	h := digest.Canonical.Digester()
	err = filepath.WalkDir(root, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := de.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		fmt.Fprintf(h.Hash(), "%s\x00%s\x00", filepath.ToSlash(rel), info.Mode())
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			fmt.Fprintf(h.Hash(), "%s\x00", target)
		case info.Mode().IsRegular():
			sum, err := fileSum(p)
			if err != nil {
				return err
			}
			fmt.Fprintf(h.Hash(), "%s\x00", sum)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return h.Digest(), nil
}

func fileSum(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// changedMount names the destination of the first mount whose digest differs.
func changedMount(before, after []MountDigest) string {
	for i := range before {
		if before[i] != after[i] {
			return before[i].Destination
		}
	}
	return ""
}

// newLayer is one layer to append to a parent: its blob on disk, and what the config
// and manifest record of it.
type newLayer struct {
	blob    string
	desc    ocispec.Descriptor
	diffID  digest.Digest
	history ocispec.History
}

// writeBlob runs fill over a temporary file in store's blobs, then moves it to the path
// its digest names.
func writeBlob(ctx context.Context, store *Store, fill func(io.Writer) (image.Layer, error)) (image.Layer, string, error) {
	dir := filepath.Join(filepath.Dir(store.Path()), "blobs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return image.Layer{}, "", fmt.Errorf("container: layer: %w", err)
	}
	f, err := os.CreateTemp(dir, ".blob-*")
	if err != nil {
		return image.Layer{}, "", fmt.Errorf("container: layer: %w", err)
	}
	defer os.Remove(f.Name())
	layer, err := fill(f)
	cerr := f.Close()
	if err != nil {
		return image.Layer{}, "", err
	}
	if cerr != nil {
		return image.Layer{}, "", fmt.Errorf("container: layer: %w", cerr)
	}
	if err := ctx.Err(); err != nil {
		return image.Layer{}, "", err
	}
	final := blobFile(store, digestToTypes(layer.Digest))
	if err := os.MkdirAll(filepath.Dir(final), 0o755); err != nil {
		return image.Layer{}, "", fmt.Errorf("container: layer: %w", err)
	}
	if err := os.Rename(f.Name(), final); err != nil {
		return image.Layer{}, "", fmt.Errorf("container: layer: %w", err)
	}
	return layer, final, nil
}

// loadLayout streams the layout at dir to the container API as one tar. It answers how
// many bytes it sent and what the API named the image.
func loadLayout(ctx context.Context, client *Client, dir string) (int64, string, error) {
	pr, pw := io.Pipe()
	counted := &countingReader{r: pr}
	go func() { _ = pw.CloseWithError(tarLayout(dir, pw)) }() // CloseWithError always returns nil
	imageID, err := client.Load(ctx, counted)
	_ = pr.CloseWithError(errors.New("container: load: the request ended")) // CloseWithError always returns nil
	return counted.n, imageID, err
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// tarLayout writes the regular files of the layout at dir as one tar, sorted by path.
// Its index.json loses every ref.name, so the image loads untagged and moves no name
// an image the user already has holds.
func tarLayout(dir string, w io.Writer) error {
	var files []string
	err := filepath.WalkDir(dir, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if de.Type().IsRegular() {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	tw := tar.NewWriter(w)
	for _, p := range files {
		if err := tarFile(tw, dir, p); err != nil {
			return err
		}
	}
	return tw.Close()
}

func tarFile(tw *tar.Writer, dir, p string) error {
	rel, err := filepath.Rel(dir, p)
	if err != nil {
		return err
	}
	if filepath.ToSlash(rel) == "index.json" {
		return tarUntaggedIndex(tw, p)
	}
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	hdr := &tar.Header{Name: filepath.ToSlash(rel), Mode: 0o644, Size: info.Size(), Typeflag: tar.TypeReg, ModTime: time.Unix(0, 0)}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err = io.Copy(tw, f)
	return err
}

func tarUntaggedIndex(tw *tar.Writer, p string) error {
	raw, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	var idx ocispec.Index
	if err := json.Unmarshal(raw, &idx); err != nil {
		return fmt.Errorf("container: load: %s: %w", p, err)
	}
	for i := range idx.Manifests {
		delete(idx.Manifests[i].Annotations, ocispec.AnnotationRefName)
	}
	out, err := json.Marshal(idx)
	if err != nil {
		return err
	}
	hdr := &tar.Header{Name: "index.json", Mode: 0o644, Size: int64(len(out)), Typeflag: tar.TypeReg, ModTime: time.Unix(0, 0)}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err = tw.Write(out)
	return err
}

// writeLayout writes parent with add appended as the layout at to. Its config's rootfs
// and history gain add, and to is replaced whole.
func writeLayout(ctx context.Context, parent parentImage, to string, add newLayer) (image.Manifest, error) {
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return image.Manifest{}, fmt.Errorf("container: layer: %w", err)
	}
	tmp, err := os.MkdirTemp(filepath.Dir(to), ".layout-*")
	if err != nil {
		return image.Manifest{}, fmt.Errorf("container: layer: %w", err)
	}
	defer os.RemoveAll(tmp)
	if err := stageLayout(parent, tmp, add); err != nil {
		return image.Manifest{}, fmt.Errorf("staging the layout for %s: %w", to, err)
	}
	if err := os.RemoveAll(to); err != nil {
		return image.Manifest{}, fmt.Errorf("container: layer: %w", err)
	}
	if err := os.Rename(tmp, to); err != nil {
		return image.Manifest{}, fmt.Errorf("container: layer: %w", err)
	}
	l, err := image.OpenLayout(ctx, to, "")
	if err != nil {
		return image.Manifest{}, fmt.Errorf("container: layer: %w", err)
	}
	return l.Manifest(ctx, image.Platform{OS: parent.platform.OS, Architecture: parent.platform.Architecture, Variant: parent.platform.Variant})
}

func stageLayout(parent parentImage, dir string, add newLayer) error {
	for _, l := range parent.manifest.Layers {
		if err := linkBlob(layoutBlob(parent.dir, l.Digest), layoutBlob(dir, l.Digest)); err != nil {
			return err
		}
	}
	if err := linkBlob(add.blob, layoutBlob(dir, add.desc.Digest)); err != nil {
		return err
	}
	config, err := appendConfig(parent, add)
	if err != nil {
		return err
	}
	configDesc, err := putBlob(dir, ocispec.MediaTypeImageConfig, config)
	if err != nil {
		return err
	}
	m := parent.manifest
	m.Config = configDesc
	m.Layers = append(slices.Clone(parent.manifest.Layers), add.desc)
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	manifestDesc, err := putBlob(dir, ocispec.MediaTypeImageManifest, raw)
	if err != nil {
		return err
	}
	manifestDesc.Platform = parent.platform
	index, err := json.Marshal(ocispec.Index{
		Versioned: m.Versioned, MediaType: ocispec.MediaTypeImageIndex,
		Manifests: []ocispec.Descriptor{manifestDesc},
	})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, ocispec.ImageIndexFile), index, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, ocispec.ImageLayoutFile), []byte(`{"imageLayoutVersion":"`+ocispec.ImageLayoutVersion+`"}`), 0o644)
}

// appendConfig is parent's config with add's DiffID and history entry appended. Every
// other member is kept as the parent wrote it.
func appendConfig(parent parentImage, add newLayer) ([]byte, error) {
	cfg := maps.Clone(parent.configRaw)
	rootfs := parent.config.RootFS
	rootfs.DiffIDs = append(slices.Clone(rootfs.DiffIDs), add.diffID)
	history := append(slices.Clone(parent.config.History), add.history)
	var err error
	if cfg["rootfs"], err = json.Marshal(rootfs); err != nil {
		return nil, err
	}
	if cfg["history"], err = json.Marshal(history); err != nil {
		return nil, err
	}
	return json.Marshal(cfg)
}

func putBlob(dir, mediaType string, data []byte) (ocispec.Descriptor, error) {
	d := digest.FromBytes(data)
	p := layoutBlob(dir, d)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return ocispec.Descriptor{}, err
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		return ocispec.Descriptor{}, err
	}
	return ocispec.Descriptor{MediaType: mediaType, Digest: d, Size: int64(len(data))}, nil
}

// linkBlob hard-links src to dst, and copies it when the two sit on different devices.
func linkBlob(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	if os.Link(src, dst) == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close() // the copy's error is the one returned
		return err
	}
	return out.Close()
}
