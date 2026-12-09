package image

import (
	"context"
	"fmt"
	"io"
	"path"
)

// ProcessLayer writes one layer of what a process did. export is the stopped container's
// root filesystem as one tar, and changed lists the paths the container API says it
// touched. Deletions, whiteouts and opaque directories are computed against parent, the
// index the process ran over, never taken from changed. createdBy is the history entry.
func ProcessLayer(ctx context.Context, parent Index, changed []string, export io.Reader, createdBy string) (Layer, error) {
	if err := ctx.Err(); err != nil {
		return Layer{}, err
	}
	if export == nil {
		return Layer{}, fmt.Errorf("image.process-layer: export is nil")
	}
	if createdBy == "" {
		return Layer{}, fmt.Errorf("image.process-layer: createdBy is empty")
	}
	for i, p := range changed {
		if p == "" || p[0] != '/' || path.Clean(p) != p {
			return Layer{}, fmt.Errorf("image.process-layer: changed[%d] %q: want an absolute clean path", i, p)
		}
	}
	return Layer{}, &UnbuiltError{Op: "image.process-layer", Missing: "comparing the export with the parent index"}
}
