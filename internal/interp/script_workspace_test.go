package interp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/std"
	"github.com/egladman/magus/types"
)

func TestLoadErrorPlacesTheFailure(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "magusfile.buzz")
	require.NoError(t, os.WriteFile(file, nil, 0o644))
	failed := &ExecError{Path: file, Err: errors.New("buzz: line 3:1: undefined: nope")}
	load := NewLoadError(&SourceLog{}, failed)

	assert.Equal(t, &LoadError{Files: []string{file}, File: file, Line: 3, Msg: "undefined: nope", Err: failed}, load)
	assert.Equal(t, "magusfile.buzz:3: undefined: nope", load.Where(root))

	unplaced := NewLoadError(&SourceLog{}, errors.New("no VCS\nsee: docs"))
	assert.Empty(t, unplaced.Files)
	assert.Equal(t, "no VCS", unplaced.Where(root))
}

func TestLoadErrorListsWhereAMissingImportWouldBe(t *testing.T) {
	missing := &buzz.MissingImportError{Path: "./policy/helper", Places: []string{"/w/policy/helper.buzz"}}
	load := NewLoadError(&SourceLog{}, &ExecError{Path: "/w/magusfile.buzz", Err: missing})
	assert.Equal(t, []string{"/w/magusfile.buzz", "/w/policy/helper.buzz"}, load.Files)
}

// A workspace that does not load still installs its edit judge, and attaches no repository.
func TestLazyScriptWorkspaceThatDoesNotLoadKeepsItsJudge(t *testing.T) {
	refused := errors.New("refused")
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "magus.yaml"), nil, 0o644))
	ctx := &lazyWorkspaceContext{
		Context: context.Background(),
		root:    root,
		open: func(context.Context, string) (*ScriptWorkspace, error) {
			return &ScriptWorkspace{LoadErr: errors.New("broken"), ApplySandbox: func(ctx context.Context) (context.Context, error) {
				return std.WithEditJudge(ctx, std.EditJudge{
					Covers: func(context.Context, string) bool { return true },
					Grade:  func(context.Context, string, []byte, []byte) error { return refused },
				}), nil
			}}, nil
		},
	}
	assert.Nil(t, types.WorkspaceFromContext(ctx))
	judge, ok := std.EditJudgeFromContext(ctx)
	require.True(t, ok)
	assert.ErrorIs(t, judge.Grade(ctx, filepath.Join(root, "a.txt"), nil, []byte("x")), refused)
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
