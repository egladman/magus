//go:build !wasm

package std

import (
	"context"
	"fmt"
)

// removable says why splice may not remove rel under root, or ""
// when it may.
//
// TODO: not built. A file may go when version control holds its
// bytes or this job's write journal shows the job made them: tracked
// and clean; tracked with changes the job's lease wrote; untracked
// and written by this job; ignored and a declared output of a
// target. Anything else is refused, naming why. Until then it refuses
// every file, so a caller built before it removes nothing.
func removable(_ context.Context, _, rel string) string {
	return fmt.Sprintf("%s: removal safety is not built yet; plan one splice\\remove per file", rel)
}

// trackedFiles lists the files the version control holding root
// tracks under a workspace-relative dir.
//
// TODO: not built. It reads the VCS index under dir, so a recursive
// removal never walks untracked files.
func trackedFiles(_ context.Context, _ string) func(dir string) ([]string, error) {
	return func(dir string) ([]string, error) {
		return nil, fmt.Errorf("%s: listing tracked files is not built yet, so plan one splice\\remove per file", dir)
	}
}
