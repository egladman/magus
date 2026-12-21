package disk

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/egladman/magus/internal/file"
	"github.com/egladman/magus/libs/codec/json"
	"github.com/egladman/magus/libs/codec/json/lines"
	"github.com/egladman/magus/libs/xdg"
	"github.com/egladman/magus/types"
)

// A day of samples at the one-minute floor.
const keepLines = 1440

// StorePath locates the machine's disk history without creating its directory.
func StorePath() (string, error) {
	base, err := xdg.StateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "magus", "disk", "space.jsonl"), nil
}

// Read returns samples in append order. A missing store has no samples.
// Report a bad line by number so the trend never silently skips a reading.
func Read(path string) ([]types.DiskSample, error) {
	store, err := lines.Read(path)
	if err != nil {
		return nil, fmt.Errorf("diskwatch: read the store %s: %w", path, err)
	}
	samples := make([]types.DiskSample, 0, len(store.Lines))
	for _, row := range store.Lines {
		s, err := decode(row.Text)
		if err != nil {
			return nil, fmt.Errorf("diskwatch: %s line %d: %w", path, row.N, err)
		}
		samples = append(samples, s)
	}
	if store.Partial {
		return nil, &lines.UnfinishedError{Path: path, Line: store.PartialLine}
	}
	return samples, nil
}

// Missing counts must not read as zero free space. Extra fields are allowed.
func decode(text []byte) (types.DiskSample, error) {
	var row struct {
		types.DiskSample
		TotalBytes *int64 `json:"total_bytes"`
		FreeBytes  *int64 `json:"free_bytes"`
	}
	if err := json.Unmarshal(text, &row); err != nil {
		return types.DiskSample{}, fmt.Errorf("decode a line: %w", err)
	}
	if row.TotalBytes == nil || row.FreeBytes == nil {
		return types.DiskSample{}, fmt.Errorf("a line carries no total_bytes or free_bytes, so it is no sample: %s", text)
	}
	row.DiskSample.TotalBytes = *row.TotalBytes
	row.DiskSample.FreeBytes = *row.FreeBytes
	return row.DiskSample, nil
}

// appendSamples publishes a batch while the caller holds path+".lock".
// Locking the store itself would strand a waiting writer on a replaced inode.
func appendSamples(path string, samples ...types.DiskSample) error {
	store, err := lines.Read(path)
	if err != nil {
		return err
	}
	if store.Partial {
		return &lines.UnfinishedError{Path: path, Line: store.PartialLine}
	}
	encoded := make([][]byte, len(samples))
	for i, s := range samples {
		encoded[i], err = json.Marshal(s)
		if err != nil {
			return fmt.Errorf("diskwatch: encode a sample: %w", err)
		}
	}
	if len(store.Lines)+len(encoded) <= 2*keepLines {
		return lines.Append(path, encoded, 0o600)
	}

	// Preserve rows verbatim, including fields this binary cannot read.
	kept := make([][]byte, 0, keepLines)
	for _, row := range store.Lines[len(store.Lines)+len(encoded)-keepLines:] {
		kept = append(kept, row.Text)
	}
	return lines.Rewrite(path, append(kept, encoded...), 0o600)
}

func writeSamples(ctx context.Context, path string, samples ...types.DiskSample) error {
	return file.WithLock(ctx, path+".lock", file.LockWait, func() error {
		return appendSamples(path, samples...)
	})
}

// TakePending claims the latest notice and marks it delivered before another
// hook can claim the same one.
func TakePending(ctx context.Context, store string, now float64) (string, error) {
	var line string
	err := file.WithLock(ctx, store+".lock", file.LockWait, func() error {
		samples, err := Read(store)
		if err != nil {
			return err
		}
		if pending := pendingLine(samples, now); pending != nil {
			line = *pending
			return appendSamples(store, types.DiskSample{At: now, Action: "said"})
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return line, nil
}
