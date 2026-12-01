//go:build !linux

package sandbox

// ABI is an *UnsupportedError off Linux, where landlock lives.
func ABI() (int, error) {
	return 0, &UnsupportedError{}
}
