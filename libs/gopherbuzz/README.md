# gopherbuzz

gopherbuzz compiles [Buzz](https://buzz-lang.dev/) to bytecode and runs it
in Go. magus embeds it to evaluate build files and scripts.

## Try it

From the repository root, run `magus run buzz-build libs/gopherbuzz`.
The [standalone runner](cmd/buzz/) accepts a script or an expression.

```sh
libs/gopherbuzz/buzz -e 'import "std"; std\print("hello");'
```

## Where to start

- For a language change, check [the upstream revision](version.go) and
  [conformance tests](conformance_test.go). The VM implements a subset of Buzz.
- For a runtime bug, follow the operation from the [compiler](compiler.go)
  to the [virtual machine](vm/). [Tracing](docs/tracing.md) helps isolate
  the instruction that fails.
- For a library function, distinguish [Buzz built-ins](std/) from
  [magus host functions](../../std/).
- For a performance change, choose a [benchmark](benchmarks/) that measures
  the work you changed.

Run `magus run test libs/gopherbuzz` from the repository root.

## Which platforms this has run on

The JIT has run on Linux amd64, Linux arm64, and macOS arm64. A successful
cross-compile alone tells us nothing about the generated code's behavior.
When changing a backend, run the differential tests on that architecture
and compare the results with the interpreter.

See the [FFI guide](docs/ffi.md) for calls into C and the
[packaging guide](docs/packaging.md) for distribution.
