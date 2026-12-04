# testpairing

Two Go analyzers over the layout of test files, as plain `analysis.Analyzer`s with
no linter-runner dependency, plus a golangci-lint module plugin in `plugin/` that
registers each under its own name.

| Linter        | Reports                                                                      |
| ------------- | ---------------------------------------------------------------------------- |
| `testpair`    | every `X_test.go` with no `X.go` beside it; an integration test off its tag  |
| `testpairing` | a test file in an external test package; optionally `_unix` names and `main` |

## How it fits

magus measures and the analyzers judge. Their only settings sit in `.golangci.yml`,
and no `analyzers.yaml` excuses them: they take no baseline and no exit.
[How the linters work](../../docs/concepts/linters.md) explains the loop.

<picture>
  <source media="(prefers-color-scheme: light)" srcset="../../docs/assets/gen/diagram-linters-loop-light.svg">
  <img alt="magus measures, the analyzers judge, and the finding says what to fix" src="../../docs/assets/gen/diagram-linters-loop.svg">
</picture>

## testpair: every test file has a pair

```text
resolver.go
resolver_test.go
resolver_edge_cases_test.go   <- narrows resolver.go; these tests belong in resolver_test.go
concurrency_test.go           <- no source file of the same name
```

A test file pairs with:

- a source file of the same stem: `resolver_test.go` and `resolver.go`;
- that stem less the build suffixes the toolchain reads, every GOOS and GOARCH plus
  `unix`: `rawconn_linux_test.go` and `rawconn.go`;
- a platform family: `tree_test.go` and `tree_linux.go` with no `tree.go`;
- its package, when it is an external test package declaring `Example` functions
  and no `Test`, `Benchmark` or `Fuzz`. godoc shows an example on the package or
  the identifier it names, never beside a file, and a file declares one package,
  so no in-package `_test.go` can take it. `testpairing` allows such a file its
  external package too, since an example shows the package as a caller imports it.
  An in-package example pairs by name like any test.

Nothing else pairs, and nothing configures it. There is no conventional-name list,
so `example_test.go`, `main_test.go`, `export_test.go`, `fuzz_test.go` and
`bench_test.go` pair with `example.go`, `main.go` and the rest or are reported.
There is no allow list and no marker comment. The plugin refuses a settings block
at config load, since every option it could take would be an exemption.

The standard library would fail this on about half its test files (660 of 1348 in
Go 1.26, excluding `src/cmd`): a suite named after a concern, such as
`concurrency_test.go`, is ordinary Go. This rule is a house rule. A suite with no
single source file to cover gets one: the code it owns (its harness, its fixture
types, the cases it walks) moves into a same-stem production file, and the suite
tests that file.

When some prefix of the stem names a source file, the message names the file the
tests belong to. A benchmark file gets its own message, since it always measures
some file.

### Build-tagged files

A test file a build constraint excludes on this platform, `store_linux_test.go` on
darwin or one behind `//go:build integration`, is in no pass's syntax. testpair
checks it anyway, from the pass's ignored files, parsing the package clause to
report at it. Source names come off disk, so a tagged source file still pairs. The
package clause holds no functions, so a tagged file of examples is reported.

### Integration tests

An integration test sits behind `//go:build integration` and is named
`TestIntegration*`, so a default `go test` never compiles it. testpair reports
either half alone:

- a function or suite method named `TestIntegration*` in a file without the tag;
- a top-level test of any other name in a file behind the tag. A suite's methods
  run under its top-level function, so their names are free there.

A file is behind the tag when its `//go:build` expression can match and every
matching combination of tags requires `integration`. For example,
`linux && integration` requires the tag. Both `integration || e2e` and
`integration || (linux && !race)` can match without it. A file that requires
the tag may add an `_integration` segment to its stem, so
`claim_integration_test.go` pairs with `claim.go` beside `claim_test.go`.

### Why its own linter name

golangci-lint reports every analyzer a plugin builds under the plugin's name. A
tree that keeps an external test package to dodge an import cycle writes
`//nolint:testpairing` on its package clause, and if pairing reported as
`testpairing` too, that one directive would silence it. Under its own name it
cannot. This repository's `hack/lint/testpairing-pairing-has-no-exemptions.buzz`
refuses the remaining exits golangci-lint gives every linter: a nolint naming
`testpair` or `all`, a bare `//nolint`, an exclusion rule, a path exclusion, and a
module run whose `--enable-only` leaves it out.

## testpairing

A test belongs in the package it tests, so a file declaring `package foo_test` is
reported. The external package is for the case where an in-package test would
close an import cycle, and that case is worth a `//nolint:testpairing` naming the
cycle rather than a silent convention.

Two options, both off by default:

- `report-unix-suffix`: any Go file named `X_unix.go` or `X_unix_test.go` is
  reported. The toolchain reads `unix` from a `//go:build` line but never from a
  file name, so the name only suggests what the tag decides. Name the platforms
  instead: `X_linux.go`, `X_darwin.go`, `X_other.go`, and `X.go` for the shared
  part.
- `report-main-tests`: any `_test.go` declaring `package main` or `package
  main_test` is reported. A test that only compiles inside the binary it drives
  usually means the code it drives never left `package main` either.

magus leaves `report-main-tests` off. Its own `cmd/magus`, `cmd/magus-utils`, the
docs generators, gopherbuzz's CLI, and termcast/swegrade all test from
inside `package main` today, and this repo moves that logic into domain packages
over time rather than in one lift (see `plans/test-layers-lint-2026-09-26.md`).

## Build suffixes

Every GOOS and GOARCH from `go tool dist list` counts, plus `unix`. An earlier
version also carried `generic`, `other`, `stub`, `posix`, and `asm` because they
read like build tags. None of them is one, and each let `resolver_generic_test.go`
beside `resolver.go` pair silently. A suffix gets added only when the toolchain
acts on it.

## Configuration

```yaml
version: "2"

linters:
  enable:
    - testpairing
    - testpair
  settings:
    custom:
      testpairing:
        type: module
        description: reports a test file outside its package, or named for unix
        original-url: github.com/egladman/magus/libs/testpairing
        settings:
          report-unix-suffix: false
          report-main-tests: false
      # testpair takes no settings block.
      testpair:
        type: module
        description: reports a test file with no source file of the same name
        original-url: github.com/egladman/magus/libs/testpairing
```

## Building the binary

golangci-lint compiles plugins in rather than loading them at runtime, so you
build a binary carrying this one. `.custom-gcl.yml` in this directory declares it,
and `golangci-lint custom` reads that file from its working directory:

```bash
cd libs/testpairing && golangci-lint custom
```

`destination: ../../gen/custom-gcl` writes `gen/custom-gcl/custom-gcl`, which reads
`.golangci.yml` exactly as the stock binary does. `magus run install .` links it.

Once `testpairing` appears in `.golangci.yml` the stock binary can no longer read
it, so every lint entry point has to move to `gen/custom-gcl/custom-gcl`.

One binary carries every in-repo plugin, so a second linter is another entry in
`plugins:` rather than a second config file.

## Standalone use

The analyzers have no golangci-lint dependency, so `singlechecker`, `multichecker`
and `go vet` tools work too:

```go
multichecker.Main(testpairing.Pairing, testpairing.Analyzer)
```

`Analyzer` runs with every option off; build another with
`testpairing.New(testpairing.Options{...})`. `Pairing` has no options.

## Not hermetic

Whether `resolver.go` exists is a directory read, not something the pass can
answer: an external test package loads with none of its package's source files.
A driver that caches analyzer results against declared package inputs, as `go
vet`'s unitchecker does, can replay a stale verdict after you add or remove a
sibling file. golangci-lint does not hit this.
