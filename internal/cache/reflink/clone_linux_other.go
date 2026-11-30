//go:build linux && !amd64 && !arm64

package reflink

import (
	"io"
	"os"
)

// probe always returns false on 32-bit Linux; no CoW fast path is available.
func probe(_ string) bool { return false }

// The Linux copy_file_range fast path requires a 64-bit int for file sizes.
func clone(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()

	_, err = io.Copy(out, in)
	return err
}
