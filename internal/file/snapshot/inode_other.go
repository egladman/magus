//go:build !unix

package snapshot

import "os"

// fileInode reports no identity where the platform offers none, so the snapshot compares
// mtime and size alone there.
func fileInode(os.FileInfo) uint64 { return 0 }
