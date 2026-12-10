//go:build !wasm

package std

var nativeModules = []Module{
	Archive, Buzz, Container, Fs, HTTP, Image, Magus, Mergequeue, Net, Os, Pipe, Proc, Splice, Term, Vcs,
}
