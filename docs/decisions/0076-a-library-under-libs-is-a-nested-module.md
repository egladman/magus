---
title: "ADR 0076: a library under libs is a nested module that imports nothing of magus outside libs"
order: 76
description: >-
  What a library magus assembles owes a program that imports it without magus. Every library under libs/ is a nested Go module that imports nothing of the magus module outside libs/, starting with libs/image and libs/oci. No executable is found on PATH, in a user directory or by scanning. Image layer inspection gets no describe nouns. How a library's commands ship with magus and alone is not decided: one command tree read by two programs and a sibling binary that magus runs are laid out as the first open question. Nothing is built.
tags: [adr, decision, libraries, modules, cli, clikit, scope, images, oci]
status: accepted (nothing built; the ship model is open)
date: 2026-12-09
---

# ADR 0076: a library under libs is a nested module that imports nothing of magus outside libs

## Context

magus joins several libraries that are useful without it: `libs/oci`, `libs/image`,
`libs/proofread`, `libs/safetyscissors`, `libs/clikit`. Each has two consumers, magus and
a program that imports it directly. A person who disagrees with parts of magus should be
able to take one library and leave the rest.

The design for image layer inspection proposed `magus describe layouts | layout | layer`.
The person questioned it on two counts: it grows a tool that already does many things,
and none of it can be taken without magus.

Measured on this tree on 2026-12-09 at `1be10ab4c`:

- 16 of the 30 directories under `libs/` have a `go.mod`. `libs/image` and `libs/oci` do
  not.
- `libs/image` imports `internal/file` and `internal/cache/reflink` (`staging.go`,
  `sbom.go`). `libs/oci` imports `internal/httpx` (`oci.go`). A program that imports
  either one requires the whole magus module.
- Of the 30, only `image`, `oci` and `testkit` import `internal/`. `conventions` and
  `testkit` import packages of the module root.
- `internal/commands/registry.go` declares 31 top-level commands. `describe` has 16 nouns.
  [ADR 0075](0075-a-process-run-in-a-container-writes-one-image-layer.md) rows 12 and 15
  plan a `container` group of about 8 more subcommands.
- `libs/proofread` already ships alone: a nested module, `cmd/proofread`, its own release
  archive and a Buzz library file. The magus module never imports it.
- `command.Command` in `libs/clikit` is a value with `Children`, `Run` and `Effect`. The
  guard refuses a magus call that this tree rejects, and it matches a magus call by the
  base name `magus` alone.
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

## Decision

Decided by the person on 2026-12-09. A row marked _planned_ is decided and not built.

| Item                                                                                                                                                                           | Enforcement                                    | State     |
| ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ---------------------------------------------- | --------- |
| Every library under `libs/` is a nested Go module. It imports nothing of the magus module outside `libs/`: no `internal/`, `cmd/`, `std/`, `types/` and no package of the root | its `go.mod`: the compiler refuses `internal/` | planned   |
| `libs/image` and `libs/oci` become nested modules first                                                                                                                        | the same                                       | planned   |
| `internal/file`, `internal/cache/reflink` and `internal/httpx` are moved under `libs/` or copied into the library, each copy with one line saying why                          | the same                                       | planned   |
| The 12 other directories under `libs/` that have no `go.mod` follow, one change each                                                                                           | the same                                       | planned   |
| No executable is found on `PATH`, in a user directory or by scanning a directory, under either ship model                                                                      | ADR 0024, Lookup; review                       | planned   |
| Image layer inspection adds no `describe layout` and no `describe layer`. The fold lives in `libs/image`                                                                       | review                                         | planned   |
| The Buzz door is the library's binding in the std `image` module. No command tree and no sibling binary registers a module                                                     | `buzzgen`, ADR 0058                            | planned   |
| How a library's commands ship with magus and alone                                                                                                                             | open question 1                                | not built |
| Which command door image inspection takes                                                                                                                                      | waits on open question 1                       | not built |

### Principles checked

- [magus is its own first consumer](../design/principles/magus-is-its-own-first-consumer.md):
  relied on, and extended from the workspace to the import graph. magus imports a library
  the way an outside program does.
- [Enforcement, not pinky promises](../design/principles/enforcement-not-pinky-promises.md):
  relied on. A nested `go.mod` makes the compiler refuse the import, so the rule needs no
  lint.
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
nothing stops the next `internal/` import. Evidence: the three imports under Context. It
reopens if tagging and releasing a module per library costs more than the imports it
prevents.

### A lint over imports, with no nested module

It lost because the compiler already refuses the import once a `go.mod` exists, and a
lint would still leave the outside program requiring the magus module. Evidence: the 16
libraries that are nested modules today import no `internal/` package. It reopens if a
library must stay in the root module for a reason this record did not find.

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

- `libs/image` and `libs/oci` get their own versions and tags, and the root `go.mod`
  requires them as it does the other nested modules.
- Three packages leave `internal/` or gain a copy under `libs/`.
- The fold and its Buzz binding can be built before open question 1 is answered. No
  command is built until it is.
- ADR 0018 D6 stays open until a command door is picked.

## Open questions

### 1. How does a library's commands ship with magus and alone?

Two models are open. Neither is the decision. Both keep the rows above: the library is a
nested module, the tree declares the name, and nothing is found on `PATH`.

**One tree, two programs.** The library exports its commands as one `command.Command`
value. Its own main package runs that value. magus includes the same value under one
name and runs it in process.

**A sibling binary.** The library's program is a file beside `magus`. `magus <name>`
finds it by ADR 0024's lookup and runs it. magus's tree still declares the name, so help
and completions do not need the file.

| Question                              | One tree, two programs                                                                | A sibling binary                                                                                   |
| ------------------------------------- | ------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------- |
| What a person installs                | one file; the standalone program is a second, optional download                       | two files that must sit together; `go install` and a one-file channel give no command              |
| What magus links                      | the command package and the library                                                   | the declaration only, if the library is not otherwise linked. `libs/image` is, for the Buzz module |
| Version skew                          | none: one build                                                                       | possible; refused by name, and needs a check both binaries can compute                             |
| Help, man pages, completions          | generated from the one value, as today                                                | generated from the declaration; the declaration and the program must agree, which the check proves |
| `magus -h`                            | gains one name                                                                        | gains one name, marked when the file is absent                                                     |
| The guard                             | the tree resolves the call and `Effect` classifies it; nothing new for `magus <name>` | the same for the call, plus the lookup checks and a stale-sibling refusal                          |
| A join with magus's record            | a function passed when magus builds the tree                                          | a path or flag passed on argv; the program reads the file itself                                   |
| Release and packaging                 | unchanged for magus; one more archive for the standalone program                      | every channel places two files; whether mise, ubi and aqua can is ADR 0024's open question         |
| The library's own cadence             | magus picks up a library release when its `go.mod` moves                              | the program can release alone, if the check allows a range                                         |
| What magus's binary stops carrying    | nothing                                                                               | the command wiring, and the library when nothing else links it                                     |
| Code added to magus and clikit        | usage text from the path, a refusal for a repeated global flag, a program-name field  | all of that, and a dispatch, a lookup, a check and two diagnostics                                 |
| Distance from the blog's "one binary" | none                                                                                  | some: a file to place before a command works                                                       |

What would settle it:

- whether the cost that matters is the count of names in `magus -h` (neither model lowers
  it) or the code magus's binary and repository carry (the sibling lowers the first, both
  lower the second);
- whether a second feature like the queue is coming that magus must not link, which gives
  ADR 0024's dispatch two users;
- whether two files install through every channel the project documents.

### 2. Which command door does image inspection take?

It waits on question 1. Until then the fold is reachable through the `image` Buzz module
alone.

### 3. Which of `container ls` and the image listing keeps the listing?

ADR 0075 row 12 plans `magus container ls <layout> [n]`, which lists layers and entries.

### 4. Is there a recorded failure that skopeo, oras or dive leave standing?

The one answer an outside tool cannot give is which call wrote a layer, which needs
magus's journal.

### 5. Are the three internal packages moved or copied?

Each is decided when its library is split.

### 6. Does `testkit` keep its imports of `internal/` and the module root?

It is test support for magus itself, and the rule as written covers it.
