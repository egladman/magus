# Calling C from Buzz

You need a C compiler on your PATH. [main.go](main.go) builds the
[C library](clib/) and runs [demo.buzz](demo.buzz), which passes a buffer
to C and reads back the result.

Run `go run .` in this directory. The example adds 40 and 2, divides 17 by
5 with a remainder, and sums the squares of 1 through 4.

See [the FFI guide](../../docs/ffi.md) for pointer ownership and lifetime.
