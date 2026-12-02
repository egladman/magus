package std

import (
	"context"
<<<<<<< 2b20c4a52
	"path/filepath"

	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
=======
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egladman/magus/internal/sandbox"
	"github.com/egladman/magus/libs/safetyscissors/sandbox/filesystem"
	"github.com/egladman/magus/types"
>>>>>>> 6746601c0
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

// AuthoringChildContext confines a child outside a named target to read-only workspace access.
func AuthoringChildContext(ctx context.Context, bin string, args []string, dir string) (context.Context, error) {
	if _, ok := EditJudgeFromContext(ctx); !ok || types.ActiveDispatchFromContext(ctx) != nil {
		return ctx, nil
	}
	// Installed hook scripts ask this same binary for a verdict and its version.
	// Check the executable identity before permitting that control-plane call.
	if filepath.IsAbs(bin) && authoringHookControl(args) && isOwnBinary(bin, dir) {
		return ctx, nil
	}
	p := sandbox.PolicyFromContext(ctx)
	if p == nil {
		return nil, errors.New("agent-authoring: standalone Buzz cannot launch a child without a read-only workspace sandbox, use a named target")
	}
	p = p.ForAuthoringChild()
	if _, err := p.KernelConfines(); err != nil {
		return nil, err
	}
	return sandbox.WithPolicy(ctx, p), nil
}

// authoringHookControl reports exactly the calls the shipped hook templates make. A
// verdict's flags vary by host, but --tee names a file the child would write.
func authoringHookControl(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "version":
		return len(args) == 1
	case "shell":
		return !slices.ContainsFunc(args, func(a string) bool {
			name, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-"), "=")
			return name == "tee" && name != a
		})
	case "session":
		return len(args) == 2 && args[1] == "--brief" || len(args) == 4 && slices.Equal(args[:3], []string{"session", "checkpoint", "--agent-name"})
	}
	return false
}

type editJudgeKey struct{}
<<<<<<< 2b20c4a52
type namespaceEditKey struct{}

// gradedPath is path as the edit judge is handed it, every symlink resolved. A rename,
// link or removal changes the entry itself, so its last element stays as written.
func gradedPath(ctx context.Context, path string) string {
=======
type spliceGradeKey struct{}
type namespaceEditKey struct{}

// GradedPath is path as an edit judge places it, every symlink resolved. A rename,
// link or removal changes the directory entry itself, so its last element stays as
// written: a workspace link to a file outside is still a workspace entry.
func GradedPath(ctx context.Context, path string) string {
>>>>>>> 6746601c0
	if ctx.Value(namespaceEditKey{}) == nil {
		return filesystem.ResolveRulePath(path)
	}
	return filepath.Join(filesystem.ResolveRulePath(filepath.Dir(path)), filepath.Base(path))
}
<<<<<<< 2b20c4a52
=======

// GradingSplice reports whether splice is grading the contents of one planned write.
func GradingSplice(ctx context.Context) bool {
	return ctx.Value(spliceGradeKey{}) != nil
}
>>>>>>> 6746601c0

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
