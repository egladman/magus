package interp

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/internal/sandbox"
	"github.com/egladman/magus/std"
)

func TestLazyWorkspaceCoversNewFileThroughSymlinkedParent(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	alias := filepath.Join(outside, "linked")
	require.NoError(t, os.Symlink(root, alias))
	require.True(t, sandbox.ContainsPath(root, filepath.Join(alias, "nested", "new.txt")))
	require.False(t, sandbox.ContainsPath(root, filepath.Join(outside, "new.txt")))
}

func TestLazyScriptWorkspaceLanguages(t *testing.T) {
	for _, tc := range []struct {
		name    string
		present bool
	}{
		{name: "absent"},
		{name: "present empty", present: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var opened int
			ctx := &lazyWorkspaceContext{
				Context: context.Background(),
				open: func(context.Context, string) (*ScriptWorkspace, error) {
					opened++
					return &ScriptWorkspace{
						ApplySandbox: func(ctx context.Context) (context.Context, error) {
							if tc.present {
								return std.WithLanguages(ctx, nil), nil
							}
							return ctx, nil
						},
					}, nil
				},
			}

			require.NoError(t, ctx.Err())
			require.Zero(t, opened)

			for range 2 {
				languages, ok := std.LanguagesFromContext(ctx)
				assert.Equal(t, tc.present, ok)
				assert.Empty(t, languages)
			}
			require.Equal(t, 1, opened)
		})
	}
}
