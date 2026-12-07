//go:build !(amd64 || arm64) || buzz_safe || buzz_unsafe

package vm

// JITListing reports ok false: this build has no JIT backend.
func JITListing(*Chunk) (code JITCode, ok bool) { return JITCode{}, false }
