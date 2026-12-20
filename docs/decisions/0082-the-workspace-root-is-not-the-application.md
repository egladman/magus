---
title: "ADR 0082: the workspace root is not the application"
order: 82
description: >-
  This repository keeps its workspace root. Its Go packages and build targets move to child projects in stages, starting with OCI and image. The root Go module and the root project each go when their last responsibility moves.
tags: [adr, decision, workspace, projects, go, modules, release]
status: draft
date: 2026-12-19
---

# ADR 0082: the workspace root is not the application

## Context

On 2026-12-19 at `e2b5e1f92`, `magus query "kind=project" -o name` listed 28
projects including `.`. The same graph listed 18 indexed manifests for
`kind=file id=~go[.]mod$`, including the root `go.mod`. For example,
`libs/diagram` has its own project and still builds in the root Go module.
`libs/secrets` has both a project and a module.

Five things coincide at the root today. Each has a different caller.

- `magus.yaml` locates the workspace. A person can start there and select any project.
- The project `.` owns targets. Its `magusfile.buzz` also registers workspace policy,
  including the guard and the remote cache.
- `go.mod` defines the module `github.com/egladman/magus`. Its local replacements
  let a checkout build against edits to sibling libraries.
- A Go client imports `github.com/egladman/magus` for the SDK. The package in
  `magus.go` assembles the interpreter, graph, guard and other product code.
- The command at `github.com/egladman/magus/cmd/magus` imports both the SDK and
  private packages. Even the first build in a fresh checkout depends on this
  layout. The `checkout.fallback` in `magus.yaml` runs `./cmd/magus` and asks it
  to run `go-build` on `.`.

## Decision

Keep the workspace root. Remove this repository's root Go module and root
project in separate, buildable steps. Other workspaces can keep either or
both. The order below follows the imports and the callers of each target.

| Step | What moves or goes                             | State       |
| ---- | ---------------------------------------------- | ----------- |
| 1    | OCI registry access, then image assembly       | in progress |
| 2    | The remaining libraries and their own checks   | planned     |
| 3    | Product code and the public Go import paths    | planned     |
| 4    | The last root targets and policy registrations | planned     |
| 5    | The empty root project                         | planned     |

### 1. Extract OCI before image

[ADR 0076](0076-a-library-under-libs-is-a-nested-module-that-imports-nothing-of-magus-outside-libs.md)
puts `libs/oci` and `libs/image` first. Image staging imports OCI, so OCI
moved first. It has its own manifest, project and test target. The credential
redirect rule lives in `libs/secrets`. Magus checks `MAGUS_OFFLINE` before
each registry or token request through `Client.CheckRequest`. The library no
longer imports `internal/httpx` or reads application settings.

Magus supplies the tool and namespace for SPDX documents and the build type
for provenance. Image history still names the commands that created each
layer. Move those names to the caller too. Preserve the layout and document
bytes when moving the module.

Before moving image, check the OCI release from an outside module and remove
image's dependencies on `internal/file` and `internal/cache/reflink`. Delete
unneeded behavior first. Keep a helper private when only image needs it.
Where callers share the same guarantees, move that behavior to a library both
can import.

### 2. Prove each library stands alone

Repeat for `diagram`, `pine` and `result`. Reuse a project where one exists. Move
a package with the types it owns, its tests and the generators that depend on
it. Update callers and regenerate bindings in that change.
[ADR 0050](0050-the-harness-is-a-module-named-safetyscissors.md) did this for
the harness in stages, leaving workspace policy with its caller.

One detail of ADR 0076 needs correcting. For a package in a module,
[Go's internal import check](https://go.dev/src/cmd/go/internal/load/pkg.go)
compares the importing package's path with the path above `internal`.
`github.com/egladman/magus/libs/oci` still has the required prefix for
`github.com/egladman/magus/internal/httpx` after it gains a `go.mod`. If the
root module is available, the import can succeed.

Have this repository's lint target check Go imports, including tests, and
module requirements. Reject a new dependency from a library back to the
product. Retire each existing exception as its owner moves. Prove the check
with a nested module that can resolve the forbidden import. For each generic
library, also build and run an example in an outside module with workspace
mode off and no local replacements. A local build alone misses stale
requirements.

### 3. Move the application once

Move the SDK, the packages it keeps private and the commands that import
those packages into one child module. Take the product's test support with
it. ADR 0076's exception for `libs/testkit` lasts while the product lives at
the root. Its tests still need the interpreter and sandbox after the move.

Choose the destination before changing a public path. Moving the SDK off the
repository root breaks the old import. Moving `cmd/magus` under the same child
also changes its Go install path. The executable can still be called `magus`.
Move `checkout.fallback` and `go-build` with the command so a fresh checkout
can still build itself at this step. Record the breaks and update examples,
imports, API locks and generated bindings together. Test both an outside SDK
client and installation of the command.

`magusfiles/release/releases.buzz` currently gives `.` the key `magus` and an
unprefixed tag, and repoints the root manifest when a dependency ships. Make
the release target update the actual importing manifests. Publish dependencies
before their consumers and use the
[Go subdirectory tag prefix](https://go.dev/ref/mod#vcs-version) for each
child module. Verify the product archive and update channel separately.
Remove the root `go.mod` and `go.sum` when no package, build, generator or
release step relies on them.

### 4. Move the last targets

Move targets as their inputs move. Finish by assigning each remaining build,
lint, generation and release target to the project that produces its result.
Follow [ADR 0077](0077-hack-is-emptied-before-it-is-judged.md) for the files a
target runs. Replace calls to `.` in bootstrap, workflows and contributor
instructions. Keep `./magus` usable from the workspace root.

For each move, compare the old and new affected plans on a change to the
moved source and a change to an unrelated project. The first must still
reach its consumers. Explain every change in the second. Check declared
outputs for a single writer. Use the typed reads and target prerequisites
of [ADR 0032](0032-one-dependency-mechanism.md) to express the edges.

### 5. Remove the empty project

First prove in a fixture that a workspace with only child projects loads its
shared policy exactly once, selects those projects from the root and runs
the guard. Keep a fixture with a real root project too. If registration
requires a root project, resolve that dependency for any workspace before
deleting this one. A fresh checkout must bootstrap, regenerate and build
with no project `.` in the graph. Leave `magus.yaml` at the root.

### Principles checked

- [magus is its own first consumer](../design/principles/magus-is-its-own-first-consumer.md)
  keeps this layout choice in the workspace and leaves other repositories free
  to own targets at the root.
- [Delete before you add](../design/principles/delete-before-you-add.md)
  applies to each helper and target before it gains a new owner.
- [Enforcement, not pinky promises](../design/principles/enforcement-not-pinky-promises.md)
  puts the import check in lint and the outside build in release verification.
- [A deliberate break never merges red](../design/principles/a-deliberate-break-never-merges-red.md)
  requires the path changes and their consumers to pass together.

## Alternatives

### Move the whole root tree to a child first

Image would still need the product's file and cache packages, and the SDK
and CLI paths would change before a single library stood alone. Reopen if
a concrete dependency prevents extracting either library in place.

### Keep the root module as a forwarding package

That preserves the SDK import while leaving a module to version and release.
The root manifest and release key would still need owners. Reopen only if a
published compatibility commitment requires the path to survive.

## Consequences

Each new module adds versions to coordinate and another outside build to run.
Each removed root target requires checking its callers for lost coverage.
The migration can stop between changes with a working checkout. Neither the
number of projects nor the number of manifests measures completion.

## Open questions

- Which child path should callers import for the SDK and install for the CLI?
- Which tag drives binary updates once the Go module uses a prefixed tag?
- Where can the workspace register shared policy without declaring a project at `.`?

## Amendments
