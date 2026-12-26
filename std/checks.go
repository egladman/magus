package std

import (
	"context"
	"path/filepath"

	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
)

// CheckRead refuses a read of path, resolved against ctx's working directory, that the
// sandbox policy on ctx denies, with the MGS2001 every fs method raises. It is nil when
// ctx carries no policy. For bindings outside this package that wrap Buzz's own stdlib,
// so those reach the same check rather than a copy of it.
func CheckRead(ctx context.Context, path string) error {
	return checkRead(ctx, resolvePath(ctx, path))
}

// CheckWrite is CheckRead for a write, raising MGS2002.
func CheckWrite(ctx context.Context, path string) error {
	return checkGradedWrite(ctx, resolvePath(ctx, path))
}

// checkGradedWrite is checkWrite for a writer whose bytes never pass through checkEdit:
// a chmod, a delete, a directory or a streamed file. The edit judge grades each path as
// a change to its directory entry, the grade a rename gets.
func checkGradedWrite(ctx context.Context, paths ...string) error {
	for _, path := range paths {
		if err := checkWrite(ctx, path); err != nil {
			return err
		}
	}
	return checkNamespaceEdit(ctx, paths...)
}

// EditJudge grades an fs write that rewrites an existing file.
// The content writers consult the one on ctx before they write.
type EditJudge struct {
	// Covers reports the absolute paths the judge grades.
	Covers func(ctx context.Context, path string) bool
	// Grade refuses the change from before to after with an error.
	Grade func(ctx context.Context, path string, before, after []byte) error
}

type editJudgeKey struct{}
type moveSourceKey struct{}

// WithMoveSource returns ctx marking the write it grades as the destination of a
// byte-identical move from the absolute path source. The judge then holds the
// destination only to comments its source did not carry.
func WithMoveSource(ctx context.Context, source string) context.Context {
	return context.WithValue(ctx, moveSourceKey{}, source)
}

// MoveSourceFromContext is the source WithMoveSource put on ctx.
func MoveSourceFromContext(ctx context.Context) (string, bool) {
	source, ok := ctx.Value(moveSourceKey{}).(string)
	return source, ok && source != ""
}

type namespaceEditKey struct{}

// gradedPath is path as the edit judge is handed it, every symlink resolved. A rename,
// link or removal changes the entry itself, so its last element stays as written.
func gradedPath(ctx context.Context, path string) string {
	if ctx.Value(namespaceEditKey{}) == nil {
		return filesystem.ResolveRulePath(path)
	}
	return filepath.Join(filesystem.ResolveRulePath(filepath.Dir(path)), filepath.Base(path))
}

type removalKey struct{}

// WithRemoval returns ctx marking the write it grades as taking its path away: a delete,
// or the source of a move. The content cannot say so, as a directory entry change carries
// none.
func WithRemoval(ctx context.Context) context.Context {
	return context.WithValue(ctx, removalKey{}, true)
}

// IsRemoval reports whether [WithRemoval] marked ctx.
func IsRemoval(ctx context.Context) bool {
	return ctx.Value(removalKey{}) != nil
}

type editPreviewKey struct{}

// IsEditPreview reports whether the edit judge was called to preview a splice.
// A preview can check permissions without spending them.
func IsEditPreview(ctx context.Context) bool {
	return ctx.Value(editPreviewKey{}) != nil
}

// WithEditJudge returns ctx carrying j for the fs writers.
// A ctx with a sandbox policy and no judge refuses every content write:
// a door that confines a script grades it too.
func WithEditJudge(ctx context.Context, j EditJudge) context.Context {
	return context.WithValue(ctx, editJudgeKey{}, j)
}

// EditJudgeFromContext is the judge WithEditJudge put on ctx.
func EditJudgeFromContext(ctx context.Context) (EditJudge, bool) {
	j, ok := ctx.Value(editJudgeKey{}).(EditJudge)
	return j, ok
}
