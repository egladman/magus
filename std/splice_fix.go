//go:build !wasm

package std

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/egladman/magus/internal/edit"
	splicev1alpha1 "github.com/egladman/magus/proto/gen/go/magus/splice/v1alpha1"
	"github.com/egladman/magus/types"
)

// SpliceFix is splice\fix. As with a patch, only planning interprets the payload.
func SpliceFix(_ context.Context, json string) (types.SpliceChange, error) {
	return types.SpliceChange{Kind: types.ChangeFix, FixJSON: json}, nil
}

// fixSites derives the paths from the proposal on every plan, including
// apply. No caller-supplied list of paths can exempt a site from policy.
func fixSites(ctx context.Context, root, payload string) ([]edit.Site, error) {
	var fix splicev1alpha1.Fix
	if err := protojson.Unmarshal([]byte(payload), &fix); err != nil {
		return nil, fmt.Errorf("decode fix: %w", err)
	}
	if fix.ApiVersion != "magus.splice/v1alpha1" {
		return nil, fmt.Errorf("unsupported fix api_version %q", fix.ApiVersion)
	}
	if len(fix.Edits) == 0 {
		return nil, errors.New("a fix needs at least one edit")
	}
	sites := make([]edit.Site, 0, len(fix.Edits))
	for i, e := range fix.Edits {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !fs.ValidPath(e.Path) || e.Path == "." || strings.ContainsAny(e.Path, "\\:\x00") || !filepath.IsLocal(e.Path) {
			return nil, fmt.Errorf("fix edit %d: expected a workspace-relative slash path, got %q", i+1, e.Path)
		}
		if e.Digest == "" || e.Start == nil || e.End == nil || e.Expected == nil || e.Replacement == nil {
			return nil, fmt.Errorf("fix edit %d in %s requires digest, start, end, expected and replacement", i+1, e.Path)
		}
		if *e.Expected == "" && *e.Replacement == "" {
			return nil, fmt.Errorf("fix edit %d in %s has no text to replace or insert", i+1, e.Path)
		}
		if err := checkRead(ctx, filepath.Join(root, filepath.FromSlash(e.Path))); err != nil {
			return nil, fmt.Errorf("fix edit %d in %s: %w", i+1, e.Path, err)
		}
		sites = append(sites, edit.Site{
			Path: e.Path, Digest: e.Digest,
			Start: types.EditPosition{Line: int(e.Start.Line), Column: int(e.Start.Column)},
			End:   types.EditPosition{Line: int(e.End.Line), Column: int(e.End.Column)},
			Old:   *e.Expected, New: *e.Replacement,
		})
	}
	return sites, nil
}
