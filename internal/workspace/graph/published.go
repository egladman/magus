package graph

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"

	"github.com/egladman/magus/internal/graph/knowledge"
	"github.com/egladman/magus/internal/log/attr"
	"github.com/egladman/magus/libs/oci"
)

// publishedShards reads missing shards from a published OCI artifact.
type publishedShards struct {
	client       *oci.Client
	ref          oci.Reference
	artifactType string
	log          *slog.Logger

	// Share the artifact and token lookup across reads.
	once sync.Once
	art  *oci.ArtifactReader
}

// PublishedShards opens the artifact lazily. Reads can miss, and writes always fail.
func PublishedShards(c *oci.Client, ref oci.Reference, artifactType string, log *slog.Logger) knowledge.RemoteShards { //nolint:ireturn // the workspace backing is chosen at runtime
	if log == nil {
		log = slog.Default()
	}
	return &publishedShards{client: c, ref: ref, artifactType: artifactType, log: log.With(attr.Component("knowledge"))}
}

func (p *publishedShards) GetShard(ctx context.Context, key string) (io.ReadCloser, error) {
	p.once.Do(func() {
		art, err := p.client.GetArtifact(ctx, p.ref, p.artifactType)
		if err != nil {
			p.log.DebugContext(ctx, "published graph unreadable",
				slog.String("ref", p.ref.String()), attr.Error(err))
			return
		}
		p.art = art
	})
	if p.art == nil {
		return nil, knowledge.ErrShardMiss
	}
	b, err := p.art.Layer(ctx, key)
	if err != nil {
		if !errors.Is(err, oci.ErrNoBlob) {
			p.log.DebugContext(ctx, "published shard fetch failed",
				slog.String("ref", p.ref.String()), slog.String("key", key), attr.Error(err))
		}
		return nil, knowledge.ErrShardMiss
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

// PutShard refuses writes because a published artifact is replaced as a whole.
func (p *publishedShards) PutShard(context.Context, string, io.Reader) error {
	return errors.New("a published graph is republished whole by `magus graph push`, never one shard at a time")
}
