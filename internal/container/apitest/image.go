package apitest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/egladman/magus/libs/codec/json"
)

const refNameAnnotation = "org.opencontainers.image.ref.name"

type descriptor struct {
	MediaType   string            `json:"mediaType,omitempty"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

type index struct {
	SchemaVersion int          `json:"schemaVersion"`
	Manifests     []descriptor `json:"manifests"`
}

type manifest struct {
	SchemaVersion int          `json:"schemaVersion"`
	Config        descriptor   `json:"config"`
	Layers        []descriptor `json:"layers"`
}

// image is one loaded image: the tree its layers make, under every name it answers
// to. names[0] is id.
type image struct {
	id    string
	names []string
	tree  *Tree
}

// loadLayout reads an OCI image layout as one tar, as POST /images/load takes it.
// Each manifest in index.json becomes an image whose id is its config digest, also
// named by its ref.name annotation.
func loadLayout(r io.Reader) ([]image, error) {
	files := map[string][]byte{}
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return nil, err
		}
		files[path.Clean(hdr.Name)] = data
	}
	var idx index
	if err := json.Unmarshal(files["index.json"], &idx); err != nil {
		return nil, fmt.Errorf("index.json: %w", err)
	}
	var out []image
	for _, d := range idx.Manifests {
		var m manifest
		if err := json.Unmarshal(files[blobPath(d.Digest)], &m); err != nil {
			return nil, fmt.Errorf("manifest %s: %w", d.Digest, err)
		}
		tree := &Tree{Nodes: map[string]Node{}}
		for _, l := range m.Layers {
			blob, ok := files[blobPath(l.Digest)]
			if !ok {
				return nil, fmt.Errorf("layer %s is not in the tar", l.Digest)
			}
			lr, err := gunzipIfGzip(blob)
			if err != nil {
				return nil, fmt.Errorf("layer %s: %w", l.Digest, err)
			}
			if err := tree.applyLayer(lr); err != nil {
				return nil, fmt.Errorf("layer %s: %w", l.Digest, err)
			}
		}
		img := image{id: m.Config.Digest, names: []string{m.Config.Digest}, tree: tree}
		if name := d.Annotations[refNameAnnotation]; name != "" {
			img.names = append(img.names, name)
		}
		out = append(out, img)
	}
	return out, nil
}

func blobPath(digest string) string {
	alg, enc, _ := strings.Cut(digest, ":")
	return path.Join("blobs", alg, enc)
}

// LayoutTar writes tree as an OCI image layout tar of one gzip layer named
// refName. That is the shape the Client's Load sends and the server's load reads.
func LayoutTar(refName string, tree *Tree) ([]byte, error) {
	var raw bytes.Buffer
	if err := tree.writeTar(&raw); err != nil {
		return nil, err
	}
	diffID := sha256.Sum256(raw.Bytes())
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	if _, err := zw.Write(raw.Bytes()); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	config, err := json.Marshal(map[string]any{
		"architecture": "amd64", "os": "linux",
		"rootfs": map[string]any{"type": "layers", "diff_ids": []string{"sha256:" + hex.EncodeToString(diffID[:])}},
	})
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{"oci-layout": []byte(`{"imageLayoutVersion":"1.0.0"}`)}
	put := func(b []byte, mediaType string) descriptor {
		sum := sha256.Sum256(b)
		d := "sha256:" + hex.EncodeToString(sum[:])
		files[blobPath(d)] = b
		return descriptor{MediaType: mediaType, Digest: d, Size: int64(len(b))}
	}
	m := manifest{
		SchemaVersion: 2,
		Config:        put(config, "application/vnd.oci.image.config.v1+json"),
		Layers:        []descriptor{put(gz.Bytes(), "application/vnd.oci.image.layer.v1.tar+gzip")},
	}
	mb, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	md := put(mb, "application/vnd.oci.image.manifest.v1+json")
	md.Annotations = map[string]string{refNameAnnotation: refName}
	files["index.json"], err = json.Marshal(index{SchemaVersion: 2, Manifests: []descriptor{md}})
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	tw := tar.NewWriter(&out)
	for _, p := range slices.Sorted(maps.Keys(files)) {
		b := files[p]
		if err := tw.WriteHeader(&tar.Header{Name: p, Mode: 0o644, Size: int64(len(b)), Typeflag: tar.TypeReg}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(b); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
