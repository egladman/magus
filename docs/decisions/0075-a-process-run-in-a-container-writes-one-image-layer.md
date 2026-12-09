---
title: "ADR 0075: a process run in a container writes one image layer"
order: 75
description: >-
  Whether magus should build the images that need a command run at build time, and how a person iterates on one without waiting. This record adds a Buzz module named container and a magus container command. One process runs in a container over an image layout, and what it changed becomes one layer that magus's own writer produces. The runtime is named in container.api and never detected. A process is tried, then kept or dropped, from the Buzz REPL or from one-shot commands, and a kept layer is a cache entry keyed by what the process could read. The loop is the REPL, the stop and the trace level ADR 0073 decided, with no second prompt. A small final image is an assemble that places paths from another layout's root filesystem. It amends ADR 0018, ADR 0003, ADR 0073 and the scope page.
tags: [adr, decision, images, oci, containers, buzz, std, macos, repl, pry, cache, journal]
status: proposed
date: 2026-12-08
---

# ADR 0075: a process run in a container writes one image layer

Evidence marks: **read** is source read at `c6c789bd6` on `main`. A linked claim about
another tool was fetched on 2026-12-08. **Not verified** marks a claim nobody has run
against a runtime yet.

## Context

### What magus builds today

[ADR 0018](0018-magus-assembles-oci-images.md) has magus assemble an image from files a
target already wrote. `image\assemble` adds at most one layer of placed files to a base
layout, and nothing runs (**read**: `std/image.go` says "Nothing in it runs a program").
The same record lists what that cannot express: an image that needs a command run at
build time, an image that installs distro packages, and an image that removes a file its
base holds. A person who needs one of those "keeps the container engine".

On macOS the container engine is a Linux virtual machine behind a socket, and the tool
that drives it is a Dockerfile. That loop is where the time goes.

### The loop that hurts

Take an image that compiles a database and its extensions from source with an LLVM
toolchain. The package install takes minutes and the compile takes longer.

- A wrong flag is found after the wait. The instruction reruns from its start, and so
  does every instruction after it.
- A Dockerfile instruction is cached by its text: "Just the command string itself is used
  to find a match"
  ([Docker, cache invalidation](https://docs.docker.com/build/cache/invalidation/)). An
  `apt-get update` line never refreshes while its text is unchanged, and nothing prints
  why a line did or did not rerun.
- A pipe in a `RUN` line fails only when its last command fails, because the line runs
  under `/bin/sh -c`. The fix is `set -o pipefail`, which `dash` does not have
  ([Docker, best practices](https://docs.docker.com/build/building/best-practices/)).
- A later instruction cannot shrink an earlier layer, so cleanup has to share one
  instruction with the install (same page). Many layers suit iteration and few suit the
  result, and the Dockerfile answer is a second stage that copies chosen paths.
- Squashing is not one thing. `docker build --squash` is experimental and merges the new
  layers ([Docker, build](https://docs.docker.com/reference/cli/docker/image/build/)).
  `podman build --squash` merges the new layers and `--squash-all` merges the base too
  ([podman-build](https://docs.podman.io/en/latest/markdown/podman-build.1.html)).
  `buildah commit --squash` merges every layer, base included
  ([buildah-commit](https://github.com/containers/buildah/blob/main/docs/buildah-commit.1.md)).

### What other tools do

| tool            | what it does                                                                                | what it leaves out                                                                                | source                                                                                                                  |
| --------------- | ------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------- |
| `docker commit` | writes a container's changes as an image                                                    | the command: the result has no recipe                                                             | [docs](https://docs.docker.com/reference/cli/docker/container/commit/)                                                  |
| buildah         | `from`, `run`, `commit` as plain commands, so a shell script is the build file              | a cache: the script reruns everything. It runs on Linux only                                      | [tutorial](https://github.com/containers/buildah/blob/main/docs/tutorials/01-intro.md)                                  |
| BuildKit        | keys each step by its definition and inputs                                                 | an answer to "why did this miss". `docker buildx debug` is experimental and throws its edits away | [solver](https://github.com/moby/buildkit/blob/master/docs/dev/solver.md)                                               |
| Earthly         | `RUN --interactive-keep` keeps what a person typed in a shell                               | the text of what they typed, so the layer cannot be rebuilt                                       | [Earthfile reference](https://github.com/earthly/earthly/blob/docs-0.8/docs/earthfile/earthfile.md)                     |
| Nix dockerTools | computes layers from store paths and runs no container                                      | any way to see the layering from the build expression                                             | [nixpkgs](https://raw.githubusercontent.com/NixOS/nixpkgs/master/doc/build-helpers/images/dockertools.section.md)       |
| apko            | declares packages in YAML with no command step                                              | everything that is not a package: its README sends that work to a Dockerfile                      | [README](https://github.com/chainguard-dev/apko)                                                                        |
| Skaffold        | chooses between a file sync and a rebuild by rules read from the last stage of a Dockerfile | the rule it applied: identical edits sync on one run and rebuild on the next                      | [file sync](https://skaffold.dev/docs/filesync/), [#5140](https://github.com/GoogleContainerTools/skaffold/issues/5140) |

No tool in that table records a tried command as a rebuildable step and also shows why
a step reran. Buildah is the nearest: every step is a command a person can run by hand.

### The runtime on a Mac

- Each runtime serves its socket at its own path. colima moved its path between releases
  and makes itself the active docker context on start
  ([colima FAQ](https://colima.run/docs/faq/)). Docker Desktop creates
  `/var/run/docker.sock` only when a setting is on
  ([Docker Desktop settings](https://docs.docker.com/desktop/settings-and-maintenance/settings/)).
  OrbStack links that path only with admin access
  ([OrbStack](https://docs.orbstack.dev/docker/)).
- Docker Desktop, colima, OrbStack and podman serve the Docker Engine API. Apple's
  `container` serves an XPC API and no socket
  ([technical overview](https://github.com/apple/container/blob/main/docs/technical-overview.md)).
- A published port binds every host address unless the caller names one
  ([podman-run](https://docs.podman.io/en/latest/markdown/podman-run.1.html),
  [OrbStack network](https://docs.orbstack.dev/docker/network)).
- A host directory shared into the VM is the slow path. OrbStack calls volumes on the
  Linux side "much faster" than bind mounts
  ([OrbStack file sharing](https://docs.orbstack.dev/docker/file-sharing)). Lima cannot
  enforce a read-only mount under virtiofs with krunkit
  ([Lima mounts](https://lima-vm.io/docs/config/mount/)).
- amd64 on Apple silicon needs Rosetta, which Docker Desktop and colima ship switched off
  ([Docker Desktop settings](https://docs.docker.com/desktop/settings-and-maintenance/settings/),
  [colima defaults](https://raw.githubusercontent.com/abiosoft/colima/main/embedded/defaults/colima.yaml)).

### The prompt, the stop and the journal magus already has

[ADR 0073](0073-buzz-debugging-is-one-stop-loop.md) found four debugging tools "each
built alone" and made them one. Its rulings bind a fifth:

- A run stops at a line or at a command, and "every stop opens pry on the running
  session".
- `--step` "pauses before a subprocess on every verb that takes it". A line stop is
  `--break`.
- "Tracing is the trace log level", and nothing else turns it on.
- The REPL is `interp.Repl` and the stop loop is `interp.Pry` (**read**:
  `internal/interp/repl.go`). The gate that pauses before a subprocess offers
  `[s]tep [c]ontinue s[k]ip [r]epl [a]bort` (**read**: `internal/interp/step_gate.go`).

[ADR 0051](0051-the-journal-is-one-package-shaped-like-log-slog.md) made the record of
what ran one concept, the journal. A `journal.Record` has a kind: `started`, `finished`,
`exec`, `output`, `result`, `scope` or `secret` (**read**:
`libs/safetyscissors/journal/record.go`). A reader keeps a kind it does not know.

### The lines this reopens

- ADR 0018: "no container execution" and "magus still runs no container, adds no
  container API to Buzz".
- [ADR 0003](0003-running-an-invocation-on-another-operating-system.md): its list of what
  magus never does ends with "or expose a container API to Buzz", and its 2026-10-23
  amendment repeats it.
- [Scope](../scope.md): "No container runtime".

The new evidence is the owner's request for this loop, the cannot-express list in ADR
0018 naming the exact images people need, and the research above.

## Decision

### One process over one layout writes one layer

`container\exec` takes an image layout, runs one process in a container made from it, and
writes a new layout holding one more layer: the paths that process added, changed or
deleted. `image\assemble` adds one layer of placed files, and `container\exec` adds one
layer of what a process did. Both add exactly one.

magus writes the layer. The runtime runs the process and answers two questions about the
stopped container: which paths changed (`GET /containers/{id}/changes`) and what they
hold (`GET /containers/{id}/archive`). The writer in `libs/image` turns that into a
layer under its existing rules: entries sorted by path, times at Unix 0, gzip at a fixed
level with no name. A deleted path becomes an OCI whiteout
([image-spec, layer.md](https://github.com/opencontainers/image-spec/blob/main/layer.md)).
The runtime's own layer blobs never reach the layout, so the bytes do not depend on which
runtime ran the process.

The process is a record with the OCI runtime-spec's field names (`args`, `env`, `cwd`,
`user`), plus three members that say what it can reach:

```buzz
at = container\exec(at, to: ".magus/img/toolchain", process: container\Process{
    args: container\bash("apt-get update && apt-get install -y --no-install-recommends clang-19 llvm-19-dev"),
    cwd: "/",
    user: "0:0",
    network: .egress,
});
at = container\exec(at, to: ".magus/img/built", process: container\Process{
    args: container\bash("./configure --with-llvm && make -j8 install"),
    cwd: "/src",
    user: "0:0",
    network: .none,
    volumes: [container\Volume{ name: "ccache", destination: "/root/.cache/ccache" }],
});
```

- `args` is an argv. No shell runs unless the argv names one. `container\bash(script)`
  returns `["/bin/bash", "-euo", "pipefail", "-c", script]`, so the strict flags are in
  the record and in the layer's history entry, and no line fails quietly through a pipe.
- `network` is required and has two values. `none` gives the container no network.
  `egress` gives it the runtime's outbound network. Nothing is published to the host,
  and no host name is added to the container.
- `mounts` lists host directories the process reads. Each is read-only, sits inside the
  workspace, and is hashed into the key. There is no writable host mount.
- `volumes` lists named directories the runtime keeps between processes, for a compiler
  cache or a package download directory. A volume is never part of a layer and never part
  of a key.
- `cwd` and `user` are required. `exec` reads neither from the image config, so two
  processes never differ by a value the record does not show.

| #  | item                                                                                                       | where                                         | State     |
| -- | ---------------------------------------------------------------------------------------------------------- | --------------------------------------------- | --------- |
| 1  | `container.api`, `MAGUS_CONTAINER_API`, `--container-api`; unset refuses naming the key                    | `internal/config`                             | planned   |
| 2  | a client for the runtime's API over a unix socket, on `net/http`, with no SDK                              | `internal/container`                          | planned   |
| 3  | an in-process runtime for tests, served on a unix socket                                                   | `internal/container/runtimetest`              | planned   |
| 4  | a layer written from a change list and a tar stream, with whiteouts and one history entry                  | `libs/image`                                  | planned   |
| 5  | the process key, and cache entries in `container/layers.jsonl` beside their blobs                          | `internal/container`                          | planned   |
| 6  | try, keep and drop over one layout                                                                         | `internal/container`                          | planned   |
| 7  | the kept layer written back over the container, so the working copy matches the layout                     | `internal/container`                          | planned   |
| 8  | the Buzz module `container`: `exec`, `try`, `keep`, `drop`, `bash`, `Process`, `Mount`, `Volume`, `Network` | the `std` package, `types/container`          | planned   |
| 9  | `magus container try`, `keep`, `drop`, `ls`, `status`, `promote`                                           | `internal/commands`                           | planned   |
| 10 | `.try`, `.keep`, `.drop`, `.ls` and `.back` in the Buzz REPL and in pry; `magus container repl` opens that REPL with `layout` bound | `internal/interp/repl.go`, `internal/commands` | planned   |
| 11 | `image\LayoutTree`: place paths from another layout's root filesystem                                      | `libs/image`, `types/image`                   | planned   |
| 12 | `magus doctor` lists the sockets it found and the line that names one                                      | `internal/doctor`                             | planned   |
| 13 | `container.emulate`: the platforms this runtime runs under emulation                                       | `internal/config`                             | planned   |
| 14 | a process with `network: .egress` runs again under the `update` charm                                      | the `std` package                             | planned   |
| 15 | a `layer` journal record for every layer written or reused, with its digest, hit or miss, and the reason   | `libs/safetyscissors/journal`, `internal/recorder` | planned   |
| 16 | `--step` pauses before a container process, and a process that fails under `--step` opens pry              | `internal/interp/step_gate.go`, `internal/container` | planned   |
| 17 | a failed `exec` leaves a failed try, and its error names the layout and the command that opens the REPL on it | `internal/container`                       | planned   |
| 18 | at the trace log level, one log record per request to the runtime                                          | `internal/container`                          | planned   |
| 19 | guides, reference pages, glossary entries and one page per refusal code                                    | `docs`                                        | planned   |
| 20 | `.shell <argv>` and `magus container shell`: an interactive shell whose changes are discarded              | `internal/container`, `internal/interp/repl.go` | proposed  |
| 21 | the console's run view lists `layer` records                                                               | `console`                                     | proposed  |
| 22 | the same tests against Docker Desktop, colima, podman machine and OrbStack                                 | a test kind charm                             | proposed  |
| 23 | a `Secret` in a process's environment, and a secret file, kept out of the record and the history          | the `std` package                             | proposed  |
| 24 | `magus container verify`: load the layout cold and compare it with the working copy                        | `internal/container`                          | proposed  |
| 25 | removing cache entries, working copies and volumes magus labeled                                           | `magus clean`                                 | proposed  |
| 26 | sharing process layers between machines through a registry                                                 | none                                          | not built |

Rows 1 to 19 are the first slice. Rows 20 to 25 follow it, and row 26 waits for a
measured need.

<!--diagram:oci-process-layer-->

### The runtime is named, never detected

`container.api` is a `unix://` URL in the user's config. `MAGUS_CONTAINER_API` and
`--container-api` set it for one environment or one call. This is the key ADR 0003
decided and never built (**read**: no `container` key in `internal/config/config.go`),
with the rules it gave: a workspace `magus.yaml` that sets it is an error, `tcp://` and
`ssh://` are refused, and magus sends no start or stop request to a VM.

Unset, every act that needs a runtime refuses with the key's name, the config file's
path and the `magus doctor` command. `magus doctor` then lists what it found and
connects to nothing: the value of `DOCKER_HOST`, the endpoint of the active docker
context, and each known socket path that exists, each with the tool that owns it and the
YAML line that would name it. The person picks one and writes it.

This was weighed against a chain that reads the config key, then `DOCKER_HOST`, then the
docker context, and prints which one won. The required key is the decision:

- colima becomes the active docker context when it starts
  ([colima FAQ](https://colima.run/docs/faq/)). Under a chain, starting a second runtime
  moves magus to it. The working copies and the volumes stay in the first, and the next
  process recompiles from nothing with one changed line of output to explain it.
- A chain makes magus a reader of Docker's context store, a file format magus does not
  own.
- ADR 0003 refused `DOCKER_HOST`, the context store and a probe of known paths for acts,
  and [Told, never guessed](../design/judgment/told-never-guessed.md) is the rule behind
  it. A check that prints candidates changes no behavior. An act that picks one does.
- The cost is one line of config, written once per machine, and `doctor` prints the
  line.

`magus container status` is the one read that connects. It prints the socket, the
runtime's name and version, the API version it serves, its operating system and
architecture, and the platforms in `container.emulate`. The client uses the API version
the runtime reports, and `status` prints it. Whether Docker and podman serve one common
version: **Not verified**.

The same test applies to every other value a tool could guess:

| value        | where it comes from                                                                                                                                                                           | what magus refuses to do                              |
| ------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------- |
| socket       | `container.api`, required                                                                                                                                                                     | read `DOCKER_HOST` or a context to act; probe a path  |
| platform     | the layout's own manifest, which `image\pull` was told (**read**: `ImagePull` takes `platform`)                                                                                               | use the host's or the runtime's architecture          |
| emulation    | `container.emulate`, a list in the user's config; a layout whose platform the runtime does not run natively is refused unless listed, and line one of the output says the process is emulated | emulate because the runtime happens to allow it       |
| network      | `Process.network`, required, `none` or `egress`                                                                                                                                               | default to either; publish a port; add a host name    |
| mounts       | `Process.mounts`, empty unless written                                                                                                                                                        | mount the workspace, the home directory or the socket |
| volumes      | `Process.volumes`, empty unless written                                                                                                                                                       | create a volume a record does not name                |
| user and cwd | `Process.user` and `Process.cwd`, required                                                                                                                                                    | inherit them from the image config                    |
| shell        | `Process.args`; for a typed line, `--line bash` or `--line argv`, required                                                                                                                    | wrap a line in `/bin/sh -c`                           |

A mount is created with the API's `Mounts` member, never `Binds`, so a source the runtime
does not share fails at create instead of arriving as an empty directory, as ADR 0003
requires. Every container, volume and working copy carries the `magus.workspace` and
`magus.use` labels that record specifies. Nothing runs privileged, and the socket is
never mounted into a container.

### Try, then keep or drop

`magus container try <layout> --network none --line argv -- <argv>` runs one process and
stops. It prints the process's output, its exit status, how long it ran, and what it
changed: counts of added, changed and deleted paths, the bytes, and the ten largest
paths. The container stays, stopped. `magus container keep <layout>` writes the layer
and the cache entry and moves the layout forward by one layer.
`magus container drop <layout>` removes the container and changes nothing else.

- A tried process waits in the runtime as a stopped container labeled with the layout's
  path, the layout's manifest digest and the process record. magus keeps no file for it.
- `keep` refuses a process that exited non-zero, and refuses when the layout has moved
  since the try.
- A failed try is replaced by the next try, and one line says so. A try that succeeded is
  never replaced: the next try refuses, naming `keep` and `drop`.
- `try` exits with the process's status, and with 71 when the process never started, the
  code ADR 0003 gave a relay that failed before its command.
- `container\exec` is a try followed by a keep. `container\try`, `container\keep` and
  `container\drop` are the same three acts in Buzz.

A person and an agent use the same commands. Every act has a one-shot subcommand with
`-o json`, per
[Human-first is the AI integration](../design/principles/human-first-is-the-ai-integration.md).

`magus container ls <layout>` lists the layers: position, whether it is from the base,
placed or from a process, size, the `created_by` text, and for a process layer its key
and network value. `ls <layout> <n>` prints that layer's entries with sizes, its deleted
paths, and each key input on its own line.

`magus container promote <layout>` prints the Buzz that rebuilds the layout: the
`image\pull` of its base and one `container\exec` per process layer, with each record in
full. `--to <file>` writes a new file and refuses an existing one. The person owns that
file from then on, and magus never rewrites it. A promoted script's first run starts no
process, because each call computes the key the kept layer was stored under.

### The prompt is the Buzz REPL, and a stop is pry

There is no image prompt. ADR 0073 made every stop open one prompt, and a second
prompt beside it is the "each built alone" that record removed. The loop is an
extension of `interp.Repl` and `interp.Pry`:

- The container commands are dot-commands of that one prompt: `.try <line>`, `.keep`,
  `.drop`, `.ls [n]` and `.back`. They exist wherever the prompt does, in `magus buzz` on
  a terminal and at every pry stop. They act on the local named `layout`, and refuse,
  naming it, when it is unbound.
- `magus container repl <layout> --network none --line bash` opens `interp.Repl` on a
  fresh session with `layout`, `network` and `line` bound and `container` and `image`
  imported, the way the step gate's `[r]` binds `cmd`, `args` and `dir` (**read**:
  `stepRepl`). It is a banner and three locals, and no loop of its own.
- A bare line is Buzz at this prompt, as at every other. `.try make -j8 install` runs a
  process in the image. `layout = container\exec(...)` and `image\open(layout)` work on
  the next line, because it is the same session.
- The prompt holds no shell state. A `cd` in one `.try` does not reach the next. The
  values every process record carries are the locals `cwd`, `user`, `env`, `mounts`,
  `volumes` and `network`, which a person reads and sets as Buzz values.
- `.back` moves `layout` to its parent and keeps the dropped layer's cache entry. The
  route to a smaller layer is to go back and try a better command, never to add a
  cleanup layer on top.
- `.level trace`, `.help` and the single reader ADR 0073 gives every prompt (its rows 7
  and 16) apply unchanged.

The words keep the one meaning ADR 0073 gave each:

| word           | meaning in ADR 0073                               | meaning here                                                                                          |
| -------------- | ------------------------------------------------- | ----------------------------------------------------------------------------------------------------- |
| stop           | a run halts at a line or at a command; pry opens  | the same. A container process is a command                                                            |
| `--step`       | pause before each subprocess                      | the same. A container process is a subprocess that runs in a container, and the gate pauses before it |
| `--break`      | a line stop                                       | unchanged, and nothing here adds one                                                                  |
| trace          | the trace log level                               | the same. `-vvv` logs each request to the runtime, and no other switch does                           |
| profile        | totals over a named region                        | unchanged. A process's duration is in its journal record                                              |

A process that makes a layer is never called a step. It is a process, and what it makes
is a layer.

Under `magus run --step`, `magus x --step` and `magus buzz --step`:

1. The gate pauses before each container process with the prompt it already has. The
   line names the argv, the layout and the network value. `[s]` runs it, `[k]` skips it,
   `[r]` opens pry with `layout` bound.
2. When the process exits non-zero, the run stops at that command a second time, after
   it, and pry opens on the running session. `layout` is the last good layout, `process`
   is the record that failed and `exit` is its status. The stopped container is a failed
   try on that layout, so `.try` runs a corrected command from the last good layer,
   `.keep` stores it, and `.shell <argv>` (row 20) opens a shell there.
3. `.continue` lets the failure propagate. The run still fails, because the script still
   holds the failing command. The kept layer is a cache entry, so the corrected script
   reuses it and starts no process.

Without `--step`, a failed `exec` stops nothing, since a flag chooses the first stop.
Its error names the layout, the exit status and
`magus container repl <layout>`, and the failed try waits there.

Whether ADR 0073's row 20, a stop where an uncaught error is raised, should cover a
failed process without `--step` is left to that row.

### Every layer is a journal record

`container\exec` and `image\assemble` emit one `journal.Record` of a new kind, `layer`,
for each layer they write or reuse. A reader that predates it keeps the line, as ADR
0051 requires.

| key           | value                                                                                         |
| ------------- | --------------------------------------------------------------------------------------------- |
| `layout`      | the layout written                                                                            |
| `position`    | the layer's index in it                                                                       |
| `source`      | `placed` or `process`                                                                         |
| `diff_id`     | the layer's DiffID                                                                            |
| `digest`      | the blob's digest                                                                             |
| `size`        | the blob's bytes                                                                              |
| `key`         | the process key; absent for a placed layer                                                    |
| `cache`       | `hit` or `miss`; absent for a placed layer                                                    |
| `reason`      | for a miss: `no entry`, `input differs`, `update charm` or `cache off`                        |
| `differs`     | for `input differs`: the key inputs that differ from the nearest entry, such as `parent` or `mounts:/src` |
| `exit`        | the process's exit status                                                                     |
| `duration_ms` | how long the process ran; 0 on a hit                                                          |

- The nearest entry is the last one stored with the same `args` over the same parent,
  and failing that the same `args` over any parent. `differs` is the answer to "what
  invalidated it". `parent` means a layer below missed first, and that layer's own
  record says why.
- The process itself is an `exec` record and its output is `output` records, the kinds
  a host subprocess already writes. `magus query output <ref>` and the journal stream
  carry all three with no second path.
- The human line for a layer is printed from the same record: `layer 4 hit <key>` or
  `layer 4 miss <key>: input differs (mounts:/src)`.
- At the trace log level the client logs one record per request: method, path, status
  and duration. That is the whole of tracing here.

### A kept layer is a cache entry

The key is the sha256 of these, encoded as one JSON object under the salt
`container.exec/v1alpha1`:

- the manifest digest of the layout the process ran over;
- `args`, `env`, `cwd`, `user` and `network`;
- for each mount, its destination and the digest of the source tree's paths, modes and
  bytes;
- for each volume, its name and destination.

The runtime's name, the host and the clock are not in it. On a hit, `exec` links the
stored blob into the new layout and starts nothing.

Entries are lines in `container/layers.jsonl` under the cache directory, one JSON object
per kept layer: the key, the parent digest, the process record, the DiffID, the blob
digest and size, the exit status, the duration, and the runtime's name and version. The
last line per key wins, per
[Everything is a file](../design/principles/everything-is-a-file.md). This is the cache,
with one more kind of entry. A target that calls `exec` is still cached as a target, and
the two compose: a target hit skips the call, and a target miss finds each process layer
by its key.

A process that reached the network read something the key cannot hold. Its entry is
keyed by its text, `ls` marks it `egress`, and it runs again under the `update` charm,
the charm that already lets `image\pull` resolve a tag (**read**: `types.CharmUpdate` in
`ImagePull`). Under `MAGUS_OFFLINE` a hit is served and a miss on an `egress` process
refuses.

A process layer is recorded, not reproduced. ADR 0018's claim that equal inputs give
byte-identical layouts holds for a placed layer. For a process layer the claim is
narrower: equal filesystem changes give equal bytes, and the cache hands back the layer
that was kept.

A layout holds at most 100 layers. The 101st is refused, naming `image\LayoutTree`.
Docker's limit is 125 ([moby layer package](https://pkg.go.dev/github.com/moby/moby/layer)).

### The working copy

After a keep, the runtime needs the new image to start the next container from. Loading
the layout sends every layer through the socket, so magus keeps a working copy in the
runtime instead:

1. It writes the kept layer's entries back over the stopped container
   (`PUT /containers/{id}/archive`), so each changed file has the layer's bytes and its
   time of Unix 0.
2. It saves that container as an image in the runtime (`POST /commit`), tagged with the
   new layout's manifest digest and labeled as magus's.

The next process starts from the working copy tagged with its parent's digest. When the
runtime has none, on a new machine or after a prune, magus loads the layout
(`POST /images/load`) and says how many bytes it sent. The runtime never pulls from a
registry: a base reaches it only from a layout `image\pull` wrote.

The working copy is disposable, and the layout is the image. Whether a container started
from a working copy and one started from a loaded layout show a process the same files,
modes, owners and times on every supported runtime: **Not verified**, and row 24 is the
check. Whether podman's compatibility API serves `changes`, `archive` and `commit` as
Docker does: **Not verified**, row 22.

### A small image is an assemble that places from another layout

The layout a loop produces holds compilers, headers and package indexes. The image to
ship holds a slim base and a few directories. `image\assemble` gains one placement:

```buzz
image\assemble(image\Spec{
    base: ".magus/img/runtime-base",
    platform: platform,
    layoutTrees: [image\LayoutTree{ layout: built, source: "/usr/local/pgsql", path: "/usr/local/pgsql" }],
    config: config,
}, layout: ".magus/img/database");
```

`LayoutTree` reads `source` from the root filesystem of another layout, which is its
layers applied in order with whiteouts honored, and places those entries with the mode,
owner and link each already has. The read streams the layer blobs and extracts nothing
to the host, so a case-insensitive macOS volume and host ownership never touch the
result. A hard link whose target lies outside `source` is refused, naming both paths.

That one placement covers both results people squash for. Placing chosen paths onto a
slim base is the small image. Placing `/` onto `scratch` is one layer holding the whole
root filesystem, with no whiteouts and none of the build's history. `assemble` still
adds one layer and still writes no whiteout. No verb merges layers in place.

### The words this design uses

magus keeps the words the OCI specs use and does not carry over a container tool's.

| word exposed                          | meaning here                                                         | why this word                                                                                           |
| ------------------------------------- | -------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------- |
| layer                                 | one changeset in an image: placed files, or what one process changed | image-spec's word, kept by ADR 0018                                                                     |
| layout                                | an OCI image layout on disk                                          | kept by ADR 0018; it is what every call takes and returns                                               |
| base                                  | the layout an image starts from                                      | kept by ADR 0018                                                                                        |
| root filesystem                       | a layout's layers applied in order                                   | the image config's `rootfs`                                                                             |
| whiteout                              | a layer entry that deletes a path below it                           | image-spec's word; `ls` shows it as a deleted path                                                      |
| history, `created_by`                 | the config's record of what made each layer                          | image-spec's words                                                                                      |
| container                             | a running instance of an image                                       | ADR 0018 reserved it for this: "a Container is a running instance"                                      |
| runtime                               | the program that serves `container.api`                              | the specs' word. Never "engine", which is the Buzz interpreter in [the glossary](../glossary/engine.md) |
| process, `args`, `env`, `cwd`, `user` | the one program a container runs                                     | runtime-spec's `process` object                                                                         |
| `exec`                                | run a process and wait for it                                        | `proc\exec` already means this on the host (**read**: `hack/remote/on-linux.buzz`)                      |
| mount                                 | a read-only host directory a process sees                            | runtime-spec's `mounts`, with its `source` and `destination`                                            |
| volume                                | a named directory the runtime keeps between processes                | the image config's `volumes`. Never "cache", which is [magus's own](../glossary/cache.md)               |
| network, `none`, `egress`             | what a process can reach                                             | plain words; two values                                                                                 |
| try, keep, drop                       | run a process; make its changes a layer; discard them                | plain verbs with no other sense in the glossary                                                         |
| promote                               | print the Buzz that rebuilds a layout                                | the owner's word for the act                                                                            |
| working copy                          | the runtime's disposable image of a layout                           | it is a copy, and the layout is the original                                                            |
| key, cache entry                      | what a kept layer is stored under                                    | [Cache](../glossary/cache.md), unchanged                                                                |
| REPL, pry                             | the Buzz prompt, and the same prompt at a stop                       | ADR 0073's, unchanged; the container commands are dot-commands of it                                    |
| stop, `--step`                        | a run halts and pry opens; pause before each subprocess              | ADR 0073's, unchanged; a container process is a command and a subprocess                                |
| trace                                 | the trace log level                                                  | ADR 0073's, unchanged                                                                                   |
| journal, `layer` record               | the record of what ran, and one line of it per layer                 | ADR 0051's, with one more kind                                                                          |

| word omitted                                          | why                                                                                                                                    |
| ----------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------- |
| Dockerfile, instruction, `RUN`, `FROM`, `COPY`, `ADD` | refused by ADR 0018, and still refused: magus parses none and maps none                                                                |
| stage, multi-stage                                    | a stage is a magus target (ADR 0018). `LayoutTree` names what the copy between stages does                                             |
| build context                                         | there is none: a process sees its mounts, and a placement names its source                                                             |
| squash, flatten                                       | three tools give "squash" three scopes, and "flatten" is in no spec. The act is a placement from a root filesystem                     |
| commit                                                | in container tools it means saving a container as an image with no recipe. `keep` always has the record. It also reads as a VCS commit |
| layer cache                                           | ADR 0018 refused the layer as a cache metaphor. The cache is magus's, and a kept layer is one entry in it                              |
| cache mount, bind mount                               | BuildKit's and Docker's terms. The two things are a volume and a mount                                                                 |
| step, as a noun for a process or a layer              | `--step` pauses before a subprocess and `.step` leaves a stop by one line (ADR 0073). The unit here is a process                       |
| breakpoint on a layer, debug mode, build log          | a stop is at a line or a command, tracing is the log level, and the log is the journal                                                 |
| image REPL, build shell                               | there is one prompt. `.shell` is a shell in a container, and it is never where a layer is made                                         |
| run                                                   | a [Run](../glossary/run.md) is one target executing, and `RUN` is the Dockerfile's                                                     |
| session                                               | a [Session](../glossary/session.md) is an agent host's conversation. The loop's state is the layout                                    |
| snapshot                                              | a [Snapshot](../glossary/snapshot.md) is one reading of live state                                                                     |
| engine                                                | the [Engine](../glossary/engine.md) is the Buzz interpreter. "Docker Engine API" appears only as that API's proper name                |
| spec, manifest                                        | no new record takes either name: [Spec](../glossary/spec.md) and [Manifest](../glossary/manifest.md) already carry two senses each     |
| module, recipe, pipeline, builder                     | [Module](../glossary/module.md) is a Buzz module; the other three name nothing here                                                    |

### What changes in the pages this reopens

Each page takes a dated amendment that points here. The text below is the change.

ADR 0018:

- "This is not dockerfile support" stays true of Dockerfiles: no parser, no instruction
  mapping, no build context. "no `RUN`, no `withExec`, no container execution, no package
  installation" now holds for the `image` module alone. "magus still runs no container,
  adds no container API to Buzz" is superseded: the `container` module runs one.
  "neither reads nor detects a runtime" changes to "reads `container.api` and detects
  nothing".
- "One new Layer per `assembleLayout`" and "No whiteouts and no deletion" stand for
  `assemble`. A process layer may hold whiteouts, and `libs/image` reads them.
- Under "What this API cannot express", the first three items become "an `image` call
  cannot; `container\exec` can". The fourth stands.
- The determinism claim covers placed layers. A process layer is recorded.
- The 2026-10-26 non-goals "in-image `RUN` / package install" and "Spec scaffolding
  generators" narrow: the first to the `image` module, the second to everything except
  `magus container promote`.
- The 2026-10-27 sentence "No program runs inside an image, and the module has no `run`"
  stands for `image`. "Running a finished image is a later decision" stands.
- Open question D6 is answered in part: `magus container ls` lists a layout's layers and
  a layer's entries, and each layer is a journal record.

ADR 0003:

- "expose a container API to Buzz" is struck from What magus never does, and the
  2026-10-23 amendment's "exposing no container API to Buzz" is superseded.
- "read `DOCKER_HOST`" narrows to "read `DOCKER_HOST` to act": `magus doctor` prints it
  as a candidate.
- `internal/container` and `container.api` from decision E are built by this record for
  a second caller. The `--platform` relay stays on hold, and the rest of the list stands:
  magus chooses no runtime, detects none, starts no VM, mounts no socket and runs nothing
  privileged.

ADR 0073:

- Under "A stop", one sentence is added: a process `container\exec` starts is a command,
  so `--step` pauses before it, and under `--step` a process that exits non-zero stops
  the run after it.
- Row 9's gate names the layout and the network value when the command is a container
  process.
- The dot-commands gain `.try`, `.keep`, `.drop`, `.ls`, `.back` and `.shell`, listed
  with `.where` and `.locals`.
- Row 19's ladder in `docs/guides/debugging.md` gains one rung after `--step`: a failed
  image process.
- Nothing in its Decision is reversed.

ADR 0051:

- The list of kinds gains `layer`, with an accessor `Layer`.

Scope:

- Under "The line", "No container runtime" gains: "The `container` module and
  `magus container` need one, named in `container.api`. A workspace that imports neither
  never needs one."
- Under "The container question", one paragraph is added: `container\exec` builds image
  layers and is not isolation for targets. A target still runs on the host, and the
  sentence that magus offers a fixed environment "at no setting" stands.

### How the first slice is built

- The contract comes first, as stubs that compile: the records in `types/container`, the
  module declaration in the `std` package, the client interface in
  `internal/container`, the `layer` record body, and the signatures `libs/image` gains.
  Each stub has one failing test.
- No test in the first slice needs a runtime. `internal/container/runtimetest` serves
  the API's endpoints on a unix socket in the test's temp directory, over an in-memory
  file tree, and a process is a Go function that edits that tree.
- The layer writer, the root filesystem reader and the key are pure functions over
  bytes, tested with tar fixtures built in the test.
- The dot-commands are tested the way `TestPryStepStopsAtEachLine` tests pry: a script
  runs through `ScriptRunner` with commands typed at each prompt
  (**read**: `internal/interp/bindings/pry_test.go`, named in ADR 0073).
- `go.mod` gains no module: the client is `net/http` with a unix dialer, as ADR 0003
  decided.

### Principles checked

- [No silent defaults](../design/judgment/no-silent-defaults.md): `network`, `cwd`,
  `user`, the socket and the line mode are required, and each refusal names the accepted
  values.
- [Told, never guessed](../design/judgment/told-never-guessed.md): no act reads
  `DOCKER_HOST`, a context or the host's architecture. `doctor` prints candidates and
  acts on none.
- [One source, every door](../design/principles/one-source-every-door.md): the prompt is
  `interp.Repl`, the stop is `interp.Pry`, and the record is the journal. The command
  line, Buzz and the dot-commands call the same three acts.
- [Sit next to the tools, never in front of them](../design/principles/sit-next-to-the-tools.md):
  the runtime is the person's own, reached at the socket they named, and `status` prints
  what answered.
- [Automation you can interrogate](../design/judgment/automation-you-can-interrogate.md):
  every hit and miss is a record with its key and its reason, and `ls <layout> <n>`
  prints a layer's key inputs.
- [A cache is an accelerator, never a dependency](../design/principles/a-cache-is-an-accelerator.md):
  a volume and a working copy are both disposable. Removing either changes a duration.
- [Corrective competence](../design/judgment/corrective-competence.md): a process is an
  argv a person can run by hand in any container, and a layer is a tar they can list.
- [A file a person edits is YAML](../design/principles/a-file-a-person-edits-is-yaml.md)
  and [Behavior is code, facts are data](../design/principles/behavior-is-code-facts-are-data.md):
  `container.api` and `container.emulate` are YAML, the cache entries are JSON Lines,
  and the build is a Buzz function.
- [One vocabulary](../glossary/one-vocabulary-rule.md): the tables above.
- [What we do not build is the product](../design/principles/what-we-do-not-build.md):
  strained. This record builds something two earlier records refused, and the
  Alternatives list what is still refused.

## Alternatives

### A. A socket chain that announces its source

Read the config key, then `DOCKER_HOST`, then the active docker context, and print which
one answered. It needs no setup on a machine with one runtime. Lost because the active
context moves when a second runtime starts
([colima FAQ](https://colima.run/docs/faq/)), so the announcement is one line among a
compile's output on the day the working copies and volumes go missing, and because it
has magus parse Docker's context store. Reopen with evidence that the one line of config
stops people from starting.

### B. Drive the runtime's own builder

Send a generated Dockerfile to `POST /build`, or run buildah in the VM. The runtime
would cache and write the layers. Lost because the layer bytes and the cache keys become
the runtime's: a line is keyed by its text
([Docker, cache invalidation](https://docs.docker.com/build/cache/invalidation/)), no
endpoint answers why a line reran, and ADR 0018's refusal to generate or parse a
Dockerfile would fall with it. Reopen if writing layers from `changes` and `archive`
fails on a supported runtime.

### C. Take the layer the runtime writes

Save the container with `POST /commit` and export that image's top layer. One call
instead of a change list and an archive read. Lost because the bytes then depend on the
runtime's tar writer and its times, so two runtimes give two digests for one change, and
magus's writer already sorts and stamps entries (**read**: `libs/image/layer.go`).
Reopen if reading changed paths through `archive` is measured slower than a full export.
Not measured.

### D. One long-lived container with a shell inside

Keep one container for the whole loop and send each line to a shell in it, so `cd` and
`export` persist. Lost because the change list is then cumulative and cannot say which
line changed a file twice, and because state a shell carries is state the record does
not show. Buildah runs each step as a fresh process for the same reason
([buildah-run](https://github.com/containers/buildah/blob/main/docs/buildah-run.1.md)).
Reopen only with a way to attribute each change to one line.

### E. Keep what a person did in an interactive shell

Open a shell, let the person work, and keep the result as a layer. Earthly's
`--interactive-keep` does this and records no text
([Earthfile reference](https://github.com/earthly/earthly/blob/docs-0.8/docs/earthfile/earthfile.md)).
Lost because the layer cannot be rebuilt and no script comes out. Row 20's shell
discards its changes. Reopen never: a layer with no record is the failure this design
exists to remove.

### F. A verb that merges layers in place

`image\squash`, with a flag for whether the base is included. Lost because the name has
three meanings across three tools (Context), a merge above a kept base must carry
whiteouts that `assemble` refuses to write, and `LayoutTree` reaches both results with a
placement. Reopen with an image that needs its base layers shared and its own layers
merged, and that picking paths cannot serve.

### G. Record the loop into a YAML file, or splice the Buzz file

A YAML list of processes that a target reads, appended by `keep`. Or `keep` edits the
magusfile. Lost because a YAML list of commands with keys is a build language in a data
file, which [Behavior is code, facts are data](../design/principles/behavior-is-code-facts-are-data.md)
rules out, and because a tool that rewrites a person's Buzz owns that file from then on.
The layout and the cache entries already hold the sequence, and `promote` prints it
once. Reopen if people keep rebuilding from the layout and never promote.

### H. One target per layer, on the target cache alone

Each process is a target, as ADR 0018's guide has each layer today, and no cache entry
is added. Lost because a target's key is the inputs its author declared, while `exec`
knows its inputs exactly: the parent digest, the record and the mounts. A target that
forgets a `readsFiles` line serves a stale layer. It also puts a ten-layer image in ten
functions. Reopen if the two caches are shown to disagree.

### I. Load the layout before every process

Keep no working copy and send the layout to the runtime each time. The container always
starts from the layout's own bytes. Lost because each process then waits for the whole
image to cross the socket, and that wait grows with the image. Not measured. Reopen, and
prefer this, if row 24 shows a working copy that differs from its layout on a supported
runtime.

### J. Writable host mounts

Mount the source tree read-write so an in-tree build works. Lost because the process
would write into the checkout, the layer would depend on files the change list never
sees, and a shared directory is the slow path on every macOS runtime
([OrbStack file sharing](https://docs.orbstack.dev/docker/file-sharing)). Sources that
must be written are placed as a layer with `image\assemble`. Reopen with a measured
build that neither a placed layer nor a volume serves.

### K. Keep the times a process wrote

Leave each file's mtime as the process set it, so no write-back is needed. Lost because
ADR 0018 fixed every layer entry at Unix 0, and because two keeps of one deterministic
command would then differ in digest. Reopen if write-back cannot be made to hold.

### L. Put everything in the `image` module

`image\exec` and `magus image`. One module to learn. Lost because "Nothing in it runs a
program" is the property that lets `image` work with no runtime, offline and in the
sandbox, and a reader can no longer tell from an import whether a magusfile needs a
socket. Reopen if the split confuses more people than it informs.

### M. magus starts its own Linux VM

No runtime to install or name. Lost because ADR 0003 refuses to start or stop a VM, a
VM manager is a second product, and Apple's `container` serves no socket to build on
([technical overview](https://github.com/apple/container/blob/main/docs/technical-overview.md)).
Reopen when a runtime with no daemon serves this API on macOS.

### N. A prompt of its own, where a bare line runs in the image

`magus container repl` as its own loop: type `make install` and it runs. Five fewer
characters per line than `.try`. Lost because it is a fifth tool built alone, against
ADR 0073: it needs its own reader, history, `.help` and level command, a bare line means
Buzz at one prompt and a shell line at another, and a stop on a failed process would
open a prompt that cannot read the script's locals. Reopen if `.try` is shown to be what
stops people, and then as a mode of the one prompt, never a second loop.

### O. A stop of its own for image builds

A flag such as `--debug-image` that opens a shell in the container when a process
fails. Lost because ADR 0073 gives a run one way to stop, a flag that chooses the first
stop and pry at every one. A shell is where a person looks, and `.try` is where a layer
is made. Reopen never while that record stands.

### P. A separate build log

Write each layer's hit, miss and reason to a file beside the layout. Lost because the
journal is the one record of what ran (ADR 0051), and `magus query output`, the stream
and the console already read it.

## Consequences

- The three images ADR 0018 sent back to a container engine are built by magus: one that
  runs a command at build time, one that installs packages, and one that removes a file
  its base holds.
- magus gains a dependency it refused twice. It is confined to one module and one
  command, and a workspace that imports neither never opens a socket.
- A wrong flag costs one process. The layers under it are cache entries, and a volume
  keeps the compiler's cache across tries.
- A person who knows `magus buzz`, pry and `--step` already knows the loop. The cost is
  the `.try` prefix on each line.
- The step gate and pry gain a caller outside `internal/proc/spawn`, so the gate's
  contract moves from "before a spawn" to "before a subprocess, wherever it runs".
- A layer from a process is not reproducible from its inputs, and the docs say so on the
  page that teaches `exec`.
- `libs/image` reads whiteouts and hard links for the first time, which the placed-file
  writer never needed.
- A value typed at the prompt is recorded in the cache entry, the journal and the
  layer's history. Until row 23, the guide tells the reader to type no token.
- Cache entries, working copies and volumes use disk in two places, the cache directory
  and the runtime's VM. Until row 25, `magus container status` prints both sizes and the
  guide gives the runtime's own prune command.
- The docs gain a guide written for a reader who has never read a Dockerfile, a page for
  naming a runtime on macOS, and one page per refusal code. The guide
  `assemble-oci-image.md` loses most of its cannot-express table, and the debugging
  guide gains one rung.

## Open questions

Each records the decision above as its first option.

1. How the socket is found.
   - (a) A required `container.api`, and `doctor` prints candidates. Decided above.
   - (b) A chain of the key, `DOCKER_HOST` and the docker context that prints its source.
   - (c) The required key, plus `magus doctor --write` that writes the single candidate
     when exactly one exists.
2. The module and the command.
   - (a) A `container` module and `magus container`, with `image` left pure. Decided
     above.
   - (b) `image\exec` and `magus image`.
   - (c) Another noun for both.
3. What a typed line becomes.
   - (a) `--line` is required: `bash` wraps the line in `bash -euo pipefail -c`, and
     `argv` splits it and refuses shell operators. Decided above.
   - (b) Always an argv, and a person types `bash -c '...'` themselves.
   - (c) A third mode for `/bin/sh`, which has no `pipefail` in `dash`.
4. The times in a process layer.
   - (a) Unix 0, with write-back so the working copy matches. Decided above.
   - (b) The times the process wrote.
   - (c) A time the record names, clamped as `SOURCE_DATE_EPOCH` is.
5. Where the kept sequence lives.
   - (a) In the layout and the cache entries, and `promote` prints Buzz once. Decided
     above.
   - (b) In a YAML file a target reads.
   - (c) `keep` splices the Buzz file.
6. A layout whose platform the runtime emulates.
   - (a) Refused unless `container.emulate` lists the platform. Decided above.
   - (b) Allowed, and line one says it is emulated.
   - (c) Refused always.
7. The small image.
   - (a) `LayoutTree` only. Decided above.
   - (b) `LayoutTree`, and a verb that merges an image's own layers above a kept base.
8. How a line reaches the image at the prompt.
   - (a) `.try <line>`, and a bare line stays Buzz. Decided above.
   - (b) `.lines container` switches the one prompt so a bare line is a try, and
     `.lines buzz` switches back.
   - (c) A prefix character, `! make install`.
9. A failed process without `--step`.
   - (a) The run fails, and the error names the REPL command and the failed try. Decided
     above.
   - (b) On a terminal, it stops in pry as it does under `--step`. This is ADR 0073's
     open row 20.
10. What pry's `.continue` does after a `.keep` at a failed process.
    - (a) The failure propagates, and the corrected script reuses the kept layer.
      Decided above.
    - (b) The kept layer stands in for the failed call and the run goes on.
