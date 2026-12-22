---
title: "ADR 0076: a library under libs is a nested module that imports nothing of magus outside libs"
order: 76
description: >-
  What a library magus assembles owes a program that imports it without magus. Every library under libs/ that holds Go is a nested Go module that imports nothing of the magus module outside libs/, starting with libs/image and libs/oci. testkit is the one named exception. A generic library's code and behavior name no magus concept, and a check holds that. No executable is found on PATH, in a user directory or by scanning. Image layer inspection gets no describe nouns. A library that only means something inside magus lives at libs/magus/<name>. A library's commands ship beside magus, as a second program magus starts, never inside the magus binary, and container\layer moves out with its socket key. Whether hack/ should exist is ADR 0077's question. libs/oci is a module and libs/image imports nothing of magus outside libs; the rest is planned.
tags: [adr, decision, libraries, modules, cli, clikit, scope, images, oci, hack]
status: proposed
date: 2026-12-09
---

# ADR 0076: a library under libs is a nested module that imports nothing of magus outside libs

## Context

magus joins several libraries that are useful without it: `libs/oci`, `libs/image`,
`libs/proofread`, `libs/safetyscissors`, `libs/clikit`. Each has two consumers, magus and
a program that imports it directly. A person who disagrees with parts of magus should be
able to take one library and leave the rest. A library written that way does not favor
magus: it reads the same to a stranger as it does to magus.

The design for image layer inspection proposed `magus describe layouts | layout | layer`.
The person questioned it on two counts: it grows a tool that already does many things,
and none of it can be taken without magus.

Measured on this tree on 2026-12-09 at `1be10ab4c`:

- `libs/` has 30 directories. Four hold no tracked file (`cmdline`, `coldread`, `diag`,
  `figure`), only a stale `coverage.out` and `.magus` caches. That leaves 26 libraries.
- 16 of the 26 have a `go.mod`. Of the 10 without one, six hold Go (`image`, `oci`,
  `diagram`, `pine`, `result`, `testkit`), three hold Buzz alone (`analyzer`, `kustomize`,
  `ssg`) and one holds TypeScript (`textsearch`).
- Three libraries import `internal/`. `libs/image` imports `internal/file` and
  `internal/cache/reflink` (`staging.go`, `sbom.go`). `libs/oci` imports `internal/httpx`
  (`oci.go`). `libs/testkit` imports `internal/interp`, `internal/proc`,
  `internal/sandbox` and `types/diff`. `libs/conventions` imports `cmd/magus` in one file.
- Behavior that favors magus, found by reading every non-test line that says "magus"
  outside an import path: `libs/clikit/command/command.go` builds help from the literal
  `"magus "`; `libs/oci/oci.go` reads `MAGUS_OFFLINE`; `libs/xdg/xdg.go` returns a
  `magus/checkouts` directory; `libs/image` writes `magus image.assemble` and
  `Tool: magus-image` into what it produces; `libs/embed` reads `MAGUS_EVAL_REPORT_ONLY`
  and names `magus run table libs/train` in an error; `libs/safetyscissors/journal` has a
  `MagusVersion` field; `libs/scipbuzz` looks for `magus.yaml` and `magusfile.buzz`;
  `libs/proofread` names four `hack/` paths.
- `internal/commands/registry.go` declares 31 top-level commands. `describe` has 16 nouns.
  [ADR 0075](0075-a-process-run-in-a-container-writes-one-image-layer.md) rows 12 and 15
  plan a `container` group of about 8 more subcommands.
- `libs/proofread` already ships alone: a nested module, `cmd/proofread`, its own release
  archive and a Buzz library file. The magus module never imports it.
- [ADR 0024](0024-magus-queue-is-a-plugin-binary.md) proposed a `magus-queue` binary that
  `magus queue` runs, found beside the resolved `magus` and never on `PATH`. It is not
  built.
- [ADR 0018](0018-magus-assembles-oci-images.md) open question D6 holds that a layout
  directory is readable by skopeo, oras and dive, and reopens an inspect verb only on
  evidence that this is not enough.

Docker runs `docker-buildx` as `docker buildx`. It searches a user directory and system
directories, runs each candidate for a metadata document on every `docker --help`, and
the plugin links Docker's CLI library to read the global flags. git, kubectl, cargo and
gh search `PATH` or a user directory with no handshake. Those details are from memory of
the tools and were not re-read for this record.

### The 26 libraries, sorted

Generic means useful to someone who never runs magus. Mixed means generic in purpose with
magus written into its behavior. Specific means it only means something inside a magus
workspace. The class is this record's reading of imports, importers and names, and each
row can be argued.

| Library          | Class    | Imports of magus outside `libs/`          | Imported from outside `libs/` (lines) | What decides the class                                                                 |
| ---------------- | -------- | ----------------------------------------- | ------------------------------------- | -------------------------------------------------------------------------------------- |
| `apiversion`     | generic  | none                                      | 12                                    | an apiVersion and kind envelope                                                        |
| `codec`          | generic  | none                                      | 427                                   | JSON and file locks                                                                    |
| `text`           | generic  | none                                      | 29                                    | plural wording                                                                         |
| `secrets`        | generic  | none                                      | 65                                    | resolve, redact and forward a secret                                                   |
| `diagnostics`    | generic  | none                                      | 16                                    | coded diagnostics                                                                      |
| `result`         | generic  | none                                      | 7                                     | the Buzz `result` module                                                               |
| `gopherbuzz`     | generic  | none                                      | 389                                   | the Buzz runtime, with its own `cmd/buzz`                                              |
| `termkit`        | generic  | none                                      | 130                                   | terminal drawing and input                                                             |
| `testpairing`    | generic  | none                                      | 0                                     | pairs a test file with its source                                                      |
| `pine`           | generic  | none                                      | 1                                     | a Buzz DOM library with `cmd/pine`                                                     |
| `ssg`            | generic  | none (Buzz)                               | by path                               | static-site helpers in Buzz                                                            |
| `textsearch`     | generic  | none (TypeScript)                         | by path                               | text search for the docs site                                                          |
| `kustomize`      | generic  | none (Buzz)                               | by path                               | kustomize manifests in Buzz; not read closely                                          |
| `proofread`      | mixed    | none                                      | 0                                     | own program and archive; names four `hack/` paths                                      |
| `clikit`         | mixed    | none                                      | 270                                   | help text built from the literal `"magus "`                                            |
| `oci`            | generic  | none                                      | 22                                    | OCI registry access; its caller supplies the offline check                             |
| `image`          | generic  | none                                      | 5                                     | OCI image assembly; its caller supplies each name written into what it produces        |
| `xdg`            | mixed    | none                                      | 58                                    | `ScratchCheckoutParent` returns `magus/checkouts`                                      |
| `embed`          | mixed    | none                                      | 15                                    | reads `MAGUS_EVAL_REPORT_ONLY`; an error names a target of this repository             |
| `safetyscissors` | mixed    | none                                      | 1063                                  | ADR 0050 makes it generic; the journal has `MagusVersion`                              |
| `scipbuzz`       | mixed    | none                                      | 1                                     | a SCIP indexer for Buzz that looks for `magus.yaml` and `magusfile.buzz`               |
| `diagram`        | specific | none                                      | 9                                     | serves the Buzz module `magus/diagram` and mirrors `magus\Dir`                         |
| `analyzer`       | specific | Buzz `magus` modules                      | by path                               | a Buzz library a magus workspace imports (ADR 0062)                                    |
| `testkit`        | specific | three `internal/`, `types/diff`           | 336                                   | test support for magus and for code built on it                                        |
| `conventions`    | specific | `cmd/magus`                               | 0                                     | Go analyzers for this repository's rules; a few (`stutter`, `errmsg`) are generic      |
| `train`          | specific | none                                      | 0                                     | trains the embedding table and runs `magus buzz --check`; only this repository runs it |

Rows `oci` and `image` were re-read on 2026-12-22: `oci` has a `go.mod` and `image` does
not yet. Every other row, count and bullet is as of 2026-12-09.

## Decision

Decided by the person on 2026-12-09. A row marked _planned_ is decided and not built.

| Item                                                                                                                                                                                                                                                         | Enforcement                                                        | State     |
| ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------ | --------- |
| Every library under `libs/` that holds Go is a nested Go module. It imports nothing of the magus module outside `libs/`: no `internal/`, `cmd/`, `std/`, `types/`, no root package                                                                           | its `go.mod`: the compiler refuses `internal/`                     | planned   |
| `libs/image` and `libs/oci` become nested modules first                                                                                                                                                                                                      | the same                                                           | in progress |
| `internal/file`, `internal/cache/reflink` and `internal/httpx` are moved under `libs/` or copied into the library, each copy with one line saying why                                                                                                        | the same                                                           | done      |
| The rule covers all of `libs/`. `diagram`, `pine` and `result` follow, one change each                                                                                                                                                                       | the same                                                           | planned   |
| `libs/testkit` is the one exception. It is test support for magus, so it imports `internal/` and stays in the root module                                                                                                                                    | the check below names it, and names no other                       | planned   |
| A generic library's code and behavior name no magus concept: no identifier, string, environment variable, program name or path that says magus. Comments are not counted                                                                                     | a `hack/lint` analyzer with a per-library count that may only fall | planned   |
| A generic library's Buzz sources import no `magus` module, apart from its own `magusfile.buzz`                                                                                                                                                               | `hack/lint/library-imports-stay-inside.buzz`, extended             | planned   |
| A generic library builds and runs one example from a module outside this repository, with no `replace` and no workspace file                                                                                                                                 | the release target, which already installs outside the repository  | planned   |
| `libs/cmdline`, `libs/coldread`, `libs/diag` and `libs/figure` are deleted. They hold only a stale `coverage.out` and `.magus` caches                                                                                                                        | review                                                             | planned   |
| No executable is found on `PATH`, in a user directory or by scanning a directory, under either ship model                                                                                                                                                    | ADR 0024, Lookup; review                                           | planned   |
| Image layer inspection adds no `describe layout` and no `describe layer`. The fold lives in `libs/image`                                                                                                                                                     | review                                                             | planned   |
| The Buzz door is the library's binding in the std `image` module. No command tree and no sibling binary registers a module                                                                                                                                   | `buzzgen`, ADR 0058                                                | planned   |
| How a library's commands ship with magus and alone                                                                                                                                                                                                           | beside, decided                                                    | planned   |
| A library that only means something inside magus lives at `libs/magus/<name>`: `diagram`, `analyzer`, `testkit` and the planned `guardrule`. This amends ADR 0062's `libs/analyzer` and `libs/guardrule` to `libs/magus/analyzer` and `libs/magus/guardrule` | the checks below read the path; a dated amendment on ADR 0062      | planned   |
| Whether `hack/` exists, and where `conventions` and `train` go                                                                                                                                                                                               | [ADR 0077](0077-hack-is-emptied-before-it-is-judged.md)            | not built |
| Which command door image inspection takes                                                                                                                                                                                                                    | waits on open question 1                                           | not built |

### What "does not favor magus" checks

A generic library passes all four. Each is a row above.

1. Its `go.mod` requires neither the magus root module nor a library under
   `libs/magus`.
2. Its code and behavior say "magus" nowhere but its own module path: no environment
   variable, hardcoded program name, path, identifier or string. Comments are not
   counted. An option such as an offline switch replaces `MAGUS_OFFLINE`, and the program
   name is passed to clikit instead of written in it.
3. Its Buzz sources import no `magus` module.
4. A module outside this repository builds and runs one example against it.

The mixed libraries become generic by fixing the behavior listed under Context.
None of them needs to move.

### Principles checked

- [magus is its own first consumer](../design/principles/magus-is-its-own-first-consumer.md):
  relied on, and extended from the workspace to the import graph. magus imports a library
  the way an outside program does, and the library holds no behavior that is true only
  for magus.
- [Enforcement, not pinky promises](../design/principles/enforcement-not-pinky-promises.md):
  relied on. The compiler refuses the import, and a count that may only fall holds the
  names, as `core-names-nothing-of-this-repository` does for the product.
- [Buzz modules live in their layer](../design/principles/buzz-modules-live-in-their-layer.md):
  relied on. A bare Buzz name already promises a generic library and `magus/*` a product
  mechanism. This record gives Go the same split.
- [A copy can be the right answer](../design/principles/a-copy-can-be-the-right-answer.md):
  relied on for the three internal packages where moving one would widen `libs/` for a
  single caller.
- [What we do not build is the product](../design/principles/what-we-do-not-build.md):
  relied on. No lookup runs a file from a directory another process can write.
- [One source, every door](../design/principles/one-source-every-door.md): relied on. The
  Buzz function and any command call one library function.
- [Capability is not a reason](../design/principles/capability-is-not-a-reason.md):
  strained. The failure the libs rule removes is measured above. Inspection still owes
  the evidence D6 asks for.
- [Break now, hold still later](../design/principles/break-now-hold-still-later.md):
  relied on. An import path that moves gets no alias.

## Alternatives

### Keep the libraries in the root module

It lost because a program that imports `libs/image` then requires the magus module, and
nothing stops the next `internal/` import. Evidence: the imports under Context. It
reopens if tagging and releasing a module per library costs more than the imports it
prevents.

### A lint over imports, with no nested module

It lost because the compiler already refuses the import once a `go.mod` exists, and a
lint would still leave the outside program requiring the magus module. Evidence: none of
the 16 libraries that are nested modules today imports an `internal/` package. It reopens
if a library must stay in the root module for a reason this record did not find.

### Count comments in the naming check

It lost because a comment changes no behavior for a stranger, and the two largest counts
are comments alone: 92 lines in `gopherbuzz` and 25 in `termkit`. Evidence: the line
counts taken for this record. It reopens if a stranger reports a doc comment that
misled them.

### `libs/workspace/<name>` for the magus-specific libraries

It lost because [Workspace](../glossary/workspace.md) is a defined term for a place, "the
magus root directory that owns a set of projects", and this would give it a second
meaning. A stranger reads `libs/workspace` as libraries belonging to this workspace,
which is the opposite of what is meant. It does not fit `testkit`, which supports Go
tests. Evidence: the glossary page; `internal/workspace` and `types/workspace.go` already
use the word; Buzz spells the same line `magus/diagram`. It reopens if the repeated word
in `magus/libs/magus` misleads readers more than a second meaning for workspace would.

### Keep the magus-specific libraries flat in `libs/`, named in a list

It lost because the list lives away from the code, and a reader of `ls libs` cannot tell
which rule a library is held to. Evidence: 26 libraries share one directory today. It
moves no import path, so it reopens if moving `testkit`'s 336 import lines fails.

### Search PATH or a user directory, as docker, git, kubectl, cargo and gh do

It lost on ADR 0024's ground: a checkout can shape `PATH`, a user directory is writable
by every process the user runs, and a scan would offer the nine `cmd/magus-*` development
binaries as commands. Evidence: ADR 0024, Lookup. It reopens when a command exists whose
name cannot be declared in the tree ahead of time, with a named author outside this
repository.

### Nouns on `describe`

It lost because it puts the wiring, the docs and the tests in magus and gives an outside
program nothing. Evidence: `describe` has 16 nouns today. It reopens if the fold needs
magus's model for more than the origin of a layer.

### A Buzz script run with `magus buzz`

It lost because help, completions and `-o` would be printed by hand, and a Buzz library
cannot add the native fold (ADR 0058). It reopens if inspection needs no Go beyond what
`image` already binds.

## Consequences

- `libs/image`, `libs/oci`, `libs/diagram`, `libs/pine` and `libs/result` get their own
  versions and tags, and the root `go.mod` requires them as it does the other nested
  modules.
- Three packages leave `internal/` or gain a copy under `libs/`.
- `diagram`, `analyzer` and `testkit` move under `libs/magus`: 336 import lines of
  `testkit`, 9 of `diagram`, and each Buzz import of `libs/analyzer`. ADR 0062 gains an
  amendment for its two paths.
- The mixed libraries each owe a change that removes magus from their behavior.
- The fold and its Buzz binding can be built before open question 1 is answered. No
  command is built until it is.
- ADR 0018 D6 stays open until a command door is picked.

## Open questions

### 1. When a library has commands of its own, are they inside magus or beside it?

Say `libs/image` gains commands that list a layout's layers. A person without magus
runs a small program built from the library. The question is what a person with magus
gets when they type `magus image ls`.

**Inside.** magus contains those commands. The small program and magus are built from
the same list of commands, so they cannot disagree. This is how every magus command works
today.

**Beside.** magus does not contain them. A second program file sits next to `magus`, and
`magus image ls` starts it. This is how `docker buildx` works, without Docker's search of
`PATH` and user directories.

What a person types, and what help prints, is the same under both.

| What differs                    | Inside                                            | Beside                                                            |
| ------------------------------- | ------------------------------------------------- | ----------------------------------------------------------------- |
| Files to install                | one                                               | two, kept in one directory                                        |
| An install that places one file | works                                             | `magus image ls` fails and names the missing file                 |
| The two can disagree            | no                                                | yes, when one is updated alone; magus must check and refuse       |
| magus the program               | grows with each library that takes this route     | stays the size it is, when nothing else in magus uses the library |
| For `libs/image` today          | no change in size: magus already uses it for Buzz | no smaller, for the same reason                                   |
| Releasing the library's tool    | with magus                                        | can be on its own schedule                                        |
| What the tool learns from magus | magus hands it a function                         | magus hands it a file path on the command line                    |
| New code to maintain            | three small additions to clikit                   | those, plus finding the file, checking it, and two error messages |
| The blog's "a single binary"    | kept                                              | bent                                                              |

Neither one shortens `magus -h`. Both add one name.

What would help decide: whether a feature is coming that magus should not contain at
all, as ADR 0024 argues for the merge queue. If so, the code for Beside gets written
anyway and the image commands could use it. If not, Inside costs less.

**Decided 2026-12-09: beside.** A library's commands never go into the magus binary.
They ship as a second program next to `magus`, which `magus <noun>` starts, as
`docker buildx` does, with no search of `PATH` or a user directory.

- `container\layer` and its socket key move out of the magus binary into that program.
- Help and man pages say which commands ship inside magus and which start the second
  program. That needs clikit pieces nobody has designed yet.
- The second program's design, how a Buzz script reaches it, and those clikit pieces
  are a job of their own. Until it lands, `container\layer` stays where it is.

### 2. Should `hack/` exist?

[ADR 0077](0077-hack-is-emptied-before-it-is-judged.md) holds it, with where
`libs/conventions` and `libs/train` go.

### 3. Which command door does image inspection take?

It waits on question 1. Until then the fold is reachable through the `image` Buzz module
alone.

### 4. Which of `container ls` and the image listing keeps the listing?

ADR 0075 row 12 plans `magus container ls <layout> [n]`, which lists layers and entries.

### 5. Is there a recorded failure that skopeo, oras or dive leave standing?

The one answer an outside tool cannot give is which call wrote a layer, which needs
magus's journal.

### 6. Are the three internal packages moved or copied?

Each is decided when its library is split.

### 7. Does `scipbuzz` split?

It is a generic indexer for Buzz that also knows a magus workspace's layout. The
workspace part could be passed in by the caller.
