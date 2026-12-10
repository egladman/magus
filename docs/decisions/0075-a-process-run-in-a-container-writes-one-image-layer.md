---
title: "ADR 0075: a process run in a container writes one image layer"
order: 75
description: >-
  Whether magus should build the images that need a command run at build time, and how a person iterates on one without waiting. This record adds a Buzz module named container. One process runs in a container over an image layout, and what it changed becomes one layer that magus's own writer produces from the container's exported root filesystem, compared against an index of the layout below it. The container API is named in container.api and never detected. A kept layer is a cache entry keyed by what the process could read. A small final image is an assemble that places paths from another layout's root filesystem. The first slice needs no container API to test and no unbuilt row of ADR 0073. Trying a process from the command line, and the same commands at the Buzz prompt, follow it. It amends ADR 0018, ADR 0003 and the scope page.
tags: [adr, decision, images, oci, containers, buzz, std, macos, repl, pry, cache, journal]
status: proposed
date: 2026-12-08
---

# ADR 0075: a process run in a container writes one image layer

Evidence marks: **read** is source read at `c6c789bd6` on `main`. A linked claim about
another tool was fetched on 2026-12-08. **Not verified** marks a claim nobody has run
against a container API yet; row 10 is the spike that checks each one.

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

### The container API on macOS

- Each tool serves its socket at its own path. colima moved its path between releases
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

### What the layer writer holds today

- An entry is a file, a symlink or a directory (**read**: `libs/image/layer.go`). There
  is no hard link, no extended attribute, no device node and no fifo.
- `Mode.Validate` refuses mode 0 (**read**: `libs/image/mode.go`). A process can write a
  file with mode 0000.
- A name starting with `.wh.` is refused, since "magus places no whiteouts" (**read**:
  `libs/image/spec.go`).

A layer made from what a process did needs all three widened.

### The prompt, the stop and the journal magus already has

[ADR 0073](0073-buzz-debugging-is-one-stop-loop.md) found four debugging tools "each
built alone" and made them one. Its rulings bind a fifth:

- A run stops at a line or at a command, and "every stop opens pry on the running
  session".
- `--step` "pauses before a subprocess on every verb that takes it". A line stop is
  `--break`.
- "Tracing is the trace log level", and nothing else turns it on.
- The REPL is `interp.Repl` and the stop loop is `interp.Pry` (**read**:
  `internal/interp/repl.go`).

Of its twenty rows, rows 1 and 2 are done. Row 7 (`.level`), row 9 (`[r]` opens pry on
the script's session) and row 16 (one reader for every prompt) are proposed. The gate's
`[r]` opens a fresh session today (**read**: `stepRepl` in
`internal/interp/step_gate.go`). Row 20, a stop where an uncaught error is raised, is
not built.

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

`container\layer` takes an image layout, runs one process in a container made from it,
and writes a new layout in another directory holding one more layer: the paths that
process added, changed or deleted. `image\assemble` adds one layer of placed files, and
`container\layer` adds one layer of what a process did. Both add exactly one, and both
read one directory and write another.

```buzz
at = container\layer(at, to: ".magus/img/toolchain",
    process: container\Process{
        args = container\bash("apt-get update && apt-get install -y --no-install-recommends clang-19 llvm-19-dev"),
        cwd = "/",
        user = container\User{ uid = 0, gid = 0 },
    },
    network: container\Network.egress);
at = container\layer(at, to: ".magus/img/built",
    process: container\Process{
        args = container\bash("./configure --with-llvm && make -j8 install"),
        cwd = "/src",
        user = container\User{ uid = 0, gid = 0 },
    },
    network: container\Network.none,
    persistentDirs: [container\PersistentDir{ name = "ccache", destination = "/root/.cache/ccache" }]);
```

- `Process` holds what the OCI runtime-spec's `process` object holds: `args`, `env`,
  `cwd` and `user`, a `User` with `uid` and `gid`. `cwd` and `user` are required. Neither
  is read from the image config, so two processes never differ by a value the call does
  not show.
- `args` is an argv. No shell runs unless the argv names one. `container\bash(script)`
  returns `["/bin/bash", "-euo", "pipefail", "-c", script]`, so the strict flags are in
  the call and in the layer's history entry, and no line fails quietly through a pipe.
- The container's environment is the layout's config `Env` with `Process.env` merged
  over it. Its entrypoint is always empty and its command is `args`. The layout's config
  is part of its manifest digest, which the key holds.
- `network` is required and has two values. `none` gives the container no network.
  `egress` gives it outbound network. Nothing is published to the host, and no host name
  is added to the container.
- `mounts` lists host directories the process reads. Each is read-only, sits inside the
  workspace, is named by its workspace-relative path, and is hashed into the key. There
  is no writable host mount.
- `persistentDirs` lists named directories kept between processes, for a compiler cache
  or a package download directory. One is never part of a layer and never part of a
  key.

A persistent directory is the one input the key cannot see. What an earlier process left
in it can change what a later one writes, and the layer that results is cached as if it
had not. It is for content a tool checks itself, such as a compiler cache keyed by
source hashes. The reference page for `PersistentDir` says so.

| #  | item                                                                                                                                                                    | where                                              | State                                      |
| -- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------- | ------------------------------------------ |
| 1  | `container.api`, `MAGUS_CONTAINER_API`, `--container-api`; unset refuses naming the key                                                                                 | `internal/config`                                  | planned (first slice)                      |
| 2  | a client for the container API over a unix socket, on `net/http`, with no SDK                                                                                           | `internal/container`                               | planned (first slice)                      |
| 3  | an in-process container API for tests, served on a unix socket; a process is a Go function over a file tree                                                             | `internal/container/apitest`                       | planned (first slice)                      |
| 4  | a root filesystem index of a layout: each path's kind, mode, owner, size, link target and extended attributes, with whiteouts honored                                   | `libs/image`                                       | planned (first slice)                      |
| 5  | a process layer written from an exported root filesystem and a change list, against the index: hard links, extended attributes, any mode, whiteouts, opaque directories | `libs/image`                                       | planned (first slice)                      |
| 6  | one history entry per process layer: the argv and the names of its env, never a value                                                                                   | `libs/image`                                       | planned (first slice)                      |
| 7  | the process key, and cache entries in `container/layers.jsonl` beside their blobs                                                                                       | `internal/container`                               | planned (first slice)                      |
| 8  | `container\layer`: load the layout, run, export, write the layer, re-hash the mounts; an `egress` layer runs again under the `update` charm                             | `internal/container`, the `std` package            | planned (first slice)                      |
| 9  | `image\LayoutTree`: place paths from another layout's root filesystem                                                                                                   | `libs/image`, `types/image`                        | planned (first slice)                      |
| 10 | a spike against one real container API, before row 8 is called done: the checks listed under "What the spike checks"                                                    | a script under `hack`                              | planned                                    |
| 11 | `magus doctor` says `container.api` is unset and prints the documented socket path of each tool as text                                                                 | `internal/doctor`                                  | planned (first slice)                      |
| 12 | `magus container try`, `keep`, `drop`, `ls`, `promote` over a layout directory edited in place under a lock                                                             | `internal/commands`, `internal/container`          | planned (second slice)                     |
| 13 | a `layer` journal record for every layer written or reused, with its digest, hit or miss, and the reason                                                                | `libs/safetyscissors/journal`, `internal/recorder` | planned (second slice)                     |
| 14 | at the trace log level, one log record per request to the container API                                                                                                 | `internal/container`                               | planned (second slice)                     |
| 15 | `magus container ping`: connect and print what answered                                                                                                                 | `internal/commands`                                | planned (second slice)                     |
| 16 | guides, reference pages, glossary entries and one page per refusal code                                                                                                 | `docs`                                             | planned (second slice)                     |
| 17 | a std module registers dot-commands with the prompt; `.try`, `.keep`, `.drop`, `.ls` and `.back` in the REPL and in pry                                                 | `internal/interp/repl.go`, the `std` package       | proposed (after ADR 0073 rows 7, 9 and 16) |
| 18 | `--step` pauses before a container process                                                                                                                              | `internal/interp/step_gate.go`                     | proposed (after ADR 0073 row 9)            |
| 19 | a retained image in the container API, so the next process starts without a load                                                                                        | `internal/container`                               | proposed (after row 10)                    |
| 20 | `.shell <argv>`: an interactive shell in a container, whose changes are discarded                                                                                       | `internal/container`                               | proposed                                   |
| 21 | device nodes and fifos in a process layer                                                                                                                               | `libs/image`                                       | proposed                                   |
| 22 | a layout whose platform the container API emulates, allowed by a `container.emulate` list                                                                               | `internal/config`                                  | proposed                                   |
| 23 | a `Secret` in a process's environment, and a secret file                                                                                                                | the `std` package                                  | proposed                                   |
| 24 | the same tests against Docker Desktop, colima, podman machine and OrbStack                                                                                              | a test kind charm                                  | proposed                                   |
| 25 | `magus clean` removes the containers, persistent directories and retained images magus labeled, and skips a waiting try                                                 | `magus clean`                                      | proposed                                   |
| 26 | the console's run view lists `layer` records                                                                                                                            | `console`                                          | proposed                                   |
| 27 | a stop after a failed container process                                                                                                                                 | left to ADR 0073 row 20                            | not built                                  |
| 28 | sharing process layers between machines through a registry                                                                                                              | none                                               | not built                                  |

The first slice is rows 1 to 9 and 11. Every one is tested with no container API and
depends on no unbuilt row of ADR 0073. Row 10 runs against one real container API and
gates calling row 8 done.

### magus writes the layer from an export and an index

magus writes the layer. The container API runs the process and answers two requests
about the stopped container:

1. `GET /containers/{id}/changes` lists the paths the process touched.
2. `GET /containers/{id}/export` streams the container's whole root filesystem as one
   tar.

The writer reads the export once. For each entry whose path is in the change list it
compares the entry with the parent's root filesystem index (row 4), and keeps it when
its kind, mode, owner, size, link target, extended attributes or bytes differ. A path
whose only difference is its time is not kept, since every time in a magus layer is
Unix 0. Entries are written sorted by path, gzip at a fixed level with no name, as
`libs/image` writes a placed layer today.

Deletions are never taken from the change list. They are computed against the index:

- A path the index holds and the export does not is deleted. The layer gets one whiteout
  for the topmost deleted path and none for its descendants.
- A directory present in both, none of whose children in the index survives in the
  export, gets one opaque whiteout in place of a whiteout per child. That covers a
  directory removed and made again.
- A path whose kind changed gets a whiteout and its new entry.
- Five paths the container API writes itself are never in a layer: `/.dockerenv`,
  `/etc/hosts`, `/etc/hostname`, `/etc/resolv.conf` and `/run/.containerenv`. A process
  that wrote one is told so in its summary.

The whiteout forms are the image-spec's
([layer.md](https://github.com/opencontainers/image-spec/blob/main/layer.md)).

A process layer holds files, directories, symlinks and hard links, with the mode, owner
and extended attributes the export carries. Any mode is kept, including 0000 and the
setuid bit. A hard link keeps its target in the same layer. A device node or a fifo is
refused, naming the path, until row 21. A placed layer keeps the rules ADR 0018 gave it.

This was weighed against two other ways to read what a process did:

| way                                                                                | faithful to                                                                                 | requests per layer             | bytes read per layer                                     |
| ---------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------- | ------------------------------ | -------------------------------------------------------- |
| `changes`, then `archive` for each changed path                                    | names and bytes. Each call returns a whole subtree, and deletions come from the list alone  | one, plus one per changed path | each changed subtree, unchanged files included           |
| `changes`, then one `export`, against the index. Decided                           | every tar header the export carries, and deletions and opaque directories computed by magus | two                            | the whole root filesystem                                |
| save the container as an image, then export that image and re-encode its top layer | the container API's own whiteouts and opaque markers                                        | three: save, export, remove    | every layer of the image, with bytes a later layer hides |

The middle row is the decision. Two requests whatever the process changed, one
sequential read, and the deletion rule is magus's own, computed from an index the
`LayoutTree` reader needs anyway. The third row reads more, needs the top layer found
inside a stream whose member order no API states, and ties the writer to each tool's
save format. Bytes and time for each row: Not measured, and row 10 measures them.

### What the spike checks

Row 10 runs one script against one real container API and records each answer in this
record's Amendments. Until then each is **Not verified**:

- the export carries owner, hard links and `security.capability` for a file a process
  wrote;
- a file with mode 0000 and a setuid file survive the round trip;
- a directory removed and made again arrives as an opaque whiteout;
- the change list names every path a process rewrote, including one rewritten to the
  same size and time;
- which of the five excluded paths appear in the change list and the export;
- `POST /images/load` accepts the tar magus writes from a layout;
- podman's compatibility API serves `changes`, `export` and `load` as Docker does;
- the bytes and seconds for one layer over a 1 GiB and a 5 GiB root filesystem, for
  each row of the table above.

The in-process API of row 3 encodes what this record assumes. A spike answer that
differs changes row 3 and row 5 in the same change.

### The container API is named, never detected

`container.api` is a `unix://` URL in the user's config. `MAGUS_CONTAINER_API` and
`--container-api` set it for one environment or one call. This is the key ADR 0003
decided and never built (**read**: no `container` key in `internal/config/config.go`),
with the rules it gave: a workspace `magus.yaml` that sets it is an error, `tcp://` and
`ssh://` are refused, and magus sends no start or stop request to a VM.

Unset, every act that needs it refuses with the key's name and the config file's path.
`magus doctor` says the key is unset and prints a fixed table: each tool and the socket
path its documentation gives. It opens no socket, tests no path, reads no docker context
and prints no environment variable. ADR 0003's "never the context store, never a probe
of known paths" and "no read verb connects" stand as written.

This was weighed against a chain that reads the config key, then `DOCKER_HOST`, then the
docker context, and prints which one won. The required key is the decision:

- colima becomes the active docker context when it starts
  ([colima FAQ](https://colima.run/docs/faq/)). Under a chain, starting a second tool
  moves magus to it. The persistent directories stay in the first, and the next process
  recompiles from nothing with one changed line of output to explain it.
- A chain makes magus a reader of Docker's context store, a file format magus does not
  own.
- [Told, never guessed](../design/judgment/told-never-guessed.md) is the rule ADR 0003
  applied, and a suggestion built from a probe is a guess with a label.
- The cost is one line of config, written once per machine.

`magus container ping` (row 15) is the one command that connects without building. A
person runs it to see what answers at the socket they named: the tool's name and
version, the API version, and its operating system and architecture. It is an act a
person asks for, and ADR 0003's rule about read verbs takes one amendment that names it.
The client uses the API version the tool reports. Whether Docker and podman serve one
common version: **Not verified**.

The same test applies to every other value a tool could guess:

| value                  | where it comes from                                                                                | what magus refuses to do                              |
| ---------------------- | -------------------------------------------------------------------------------------------------- | ----------------------------------------------------- |
| socket                 | `container.api`, required                                                                          | read `DOCKER_HOST` or a context; test a path          |
| platform               | the layout's own manifest, which `image\pull` was told (**read**: `ImagePull` takes `platform`)    | use the host's or the container API's architecture    |
| emulation              | refused: a layout whose platform the container API does not run natively is an error, until row 22 | emulate because the tool happens to allow it          |
| network                | the `network` argument, required, `none` or `egress`                                               | default to either; publish a port; add a host name    |
| mounts                 | the `mounts` argument, empty unless written                                                        | mount the workspace, the home directory or the socket |
| persistent directories | the `persistentDirs` argument, empty unless written                                                | create one a call does not name                       |
| user and cwd           | `Process.user` and `Process.cwd`, required                                                         | inherit them from the image config                    |
| environment            | the layout's config `Env`, then `Process.env`                                                      | pass the host's environment; keep an entrypoint       |
| shell                  | `Process.args`; for a line typed at the command line, `--wrap bash` or `--wrap none`, required     | wrap a line in `/bin/sh -c`                           |

A mount is created with the API's `Mounts` member, never `Binds`, so a source the tool
does not share fails at create instead of arriving as an empty directory, as ADR 0003
requires. Each mount is hashed before the process starts and again after it stops. A
mount that changed in between refuses the layer, naming the mount, because Lima cannot
enforce a read-only mount under one of its drivers (Context). Nothing runs privileged,
and the socket is never mounted into a container.

Every container carries the labels ADR 0003 specifies. A persistent directory carries
`magus.workspace` and `magus.use`.

### The first slice loads the layout before every process

Before a process, magus sends the layout to the container API (`POST /images/load`) and
creates the container from it. Every layer crosses the socket each time, and magus says
how many bytes it sent. The container then starts from the layout's own bytes, so no
second copy of the image can differ from it. The container API never pulls from a
registry: a base reaches it only from a layout `image\pull` wrote.

Row 19 is the faster path, and it waits for row 10. It saves the stopped container as
an image in the container API, a retained image, tagged with the new layout's manifest
digest. Its design is fixed here so it is not rediscovered:

- the save request carries a config body equal to the layout's config, so no
  environment, command or entrypoint of the container leaks into the next process;
- before the save, the kept layer's entries are written back over the container, so
  each changed file has the layer's bytes and a time of Unix 0;
- a retained image is disposable, and a layout with none is loaded.

### A kept layer is a cache entry

The key is the sha256 of these, encoded as one JSON object under the salt
`container.layer/v1alpha1`:

- the manifest digest of the layout the process ran over;
- `args`, `env`, `cwd`, `user` and `network`;
- for each mount, its destination and the digest of the source tree's paths, modes and
  bytes;
- for each persistent directory, its name and destination.

The tool's name, the host and the clock are not in it. On a hit, `container\layer` links
the stored blob into the new layout and starts nothing. A hit and a miss each print one
line naming the key.

Entries are lines in `container/layers.jsonl` under the cache directory, one JSON object
per kept layer: the key, the parent digest, the call's arguments, the DiffID, the blob
digest and size, the exit status, the duration, and the tool's name and version. Env
values are in this local line, because `promote` prints them back, and nowhere else: the
layer's history entry and the journal hold the argv and the names. The history entry
has no `created`, as ADR 0018 decided, so a time never enters the manifest digest the
next key holds. The last line per key wins, per
[Everything is a file](../design/principles/everything-is-a-file.md). This is the cache,
with one more kind of entry. A target that calls `container\layer` is still cached as a
target, and the two compose: a target hit skips the call, and a target miss finds each
process layer by its key.

A process that reached the network read something the key cannot hold. Its entry is
keyed by its text, and it runs again under the `update` charm, the charm that already
lets `image\pull` resolve a tag (**read**: `types.CharmUpdate` in `ImagePull`). Under
`MAGUS_OFFLINE` a hit is served and a miss on an `egress` process refuses.

A process layer is recorded, not reproduced. ADR 0018's claim that equal inputs give
byte-identical layouts holds for a placed layer. For a process layer the claim is
narrower: equal filesystem changes give equal bytes, and the cache hands back the layer
that was kept.

A layout holds at most 125 layers, the limit Docker's layer store sets
([moby layer package](https://pkg.go.dev/github.com/moby/moby/layer)). The next one is
refused, naming `image\LayoutTree`.

### A small image is an assemble that places from another layout

The layout a loop produces holds compilers, headers and package indexes. The image to
ship holds a slim base and a few directories. `image\assemble` gains one placement:

```buzz
image\assemble(image\Spec{
    base = ".magus/img/runtime-base",
    platform = platform,
    layoutTrees = [image\LayoutTree{ layout = built, source = "/usr/local/pgsql", path = "/usr/local/pgsql" }],
    config = config,
}, layout: ".magus/img/database");
```

`LayoutTree` reads `source` from the root filesystem of another layout, through the
index of row 4, and places those entries with the mode, owner and link each already
has. `Tree` asks for a `modePolicy` because a host directory's modes and owners are the
host's. An image's are already portable, so `LayoutTree` keeps them and has no policy.
The read streams the layer blobs and extracts nothing to the host, so a
case-insensitive macOS volume and host ownership never touch the result. A hard link
whose target lies outside `source` is refused, naming both paths.

That one placement covers both results people squash for. Placing chosen paths onto a
slim base is the small image. Placing `/` onto `scratch` is one layer holding the whole
root filesystem, with no whiteouts and none of the build's history. `assemble` still
adds one layer and still writes no whiteout. No verb merges layers in place.

### Try, then keep or drop, in the second slice

Row 12 splits `container\layer` into its two halves at the command line, for a person
or an agent who does not yet know the command that works.

`magus container try <layout> --network none --cwd / --user 0:0 --wrap none -- <argv>`
runs one process and stops. It prints the process's output, its exit status, how long it
ran, and what it changed: counts of added, changed and deleted paths, the bytes, and the
ten largest paths. `magus container keep <layout>` writes the layer and the cache entry.
`magus container drop <layout>` removes the container and changes nothing else.

- Here `<layout>` is one directory edited in place, where `container\layer` reads one
  and writes another. `keep` adds the blobs and replaces `index.json` by an atomic
  rename, under a lock file beside the directory. Earlier manifests stay as blobs, and
  each cache entry names its parent, so `magus container back <layout>` points
  `index.json` at the parent.
- A tried process waits as a stopped container labeled `magus.try` with the layout's
  manifest digest, beside the call's arguments. Cleanup skips a container that carries
  `magus.try`, whatever its `magus.invocation` and pid say. `drop`, and `magus clean`
  with row 25, are what remove one.
- `keep` takes the lock, compares the label's digest with `index.json`, and refuses
  when they differ. It refuses a process that exited non-zero.
- A failed try is replaced by the next try, and one line says so. A try that succeeded is
  never replaced: the next try refuses, naming `keep` and `drop`.
- `--network`, `--cwd`, `--user` and `--wrap` are required. `--like <n>` takes all four,
  and the mounts and persistent directories, from the cache entry of layer `n`, and
  prints the values it took.
- `try` exits with the process's status, and with 71 when the process never started, the
  code ADR 0003 gave a relay that failed before its command.
- In Buzz there is `container\layer` and nothing else. A script that knows its command
  has no use for a waiting try.

`magus container ls <layout>` lists the layers: position, whether it is from the base,
placed or from a process, size, the `created_by` text, and for a process layer its key
and network value. `ls <layout> <n>` prints that layer's entries with sizes, its deleted
paths, and each key input on its own line.

`magus container promote <layout>` prints the Buzz that rebuilds the layout: the
`image\pull` of its base and one `container\layer` per process layer, with each argument
in full. `--to <file>` writes a new file and refuses an existing one. The person owns
that file from then on, and magus never rewrites it. A promoted script's first run
starts no process, because each call computes the key the kept layer was stored under.

Every act has a one-shot subcommand with `-o json`, so a person and an agent use the
same commands, per
[Human-first is the AI integration](../design/principles/human-first-is-the-ai-integration.md).

### There is no image prompt

ADR 0073 made every stop open one prompt, and a second prompt beside it is the "each
built alone" that record removed. So the loop at a prompt is an extension of
`interp.Repl` and `interp.Pry`, and it waits for the rows of ADR 0073 it stands on.

Row 17, after ADR 0073 rows 7, 9 and 16:

- A std module registers dot-commands with the prompt through one seam. The REPL's and
  pry's command switches are fixed lists today (**read**: `internal/interp/repl.go`),
  and `interp` learns nothing about containers.
- `container` registers `.try <line>`, `.keep`, `.drop`, `.ls [n]` and `.back`. They
  call the acts of row 12.
- The commands read two locals and no others: `layout`, a path, and `try`, one typed
  `container\Try` value holding the process, network, mounts, persistent directories
  and wrap mode. A local of another type under either name refuses the command, naming
  the type it wants. A script's own `user` or `cwd` local feeds nothing.
- A bare line is Buzz at this prompt, as at every other. The prompt holds no shell
  state: a `cd` in one `.try` does not reach the next.
- `magus container repl <layout>` opens `interp.Repl` with those two locals bound. It
  is a banner and two values, and no loop of its own.

The words keep the one meaning ADR 0073 gave each:

| word                | meaning in ADR 0073                              | meaning here                                                                     |
| ------------------- | ------------------------------------------------ | -------------------------------------------------------------------------------- |
| stop                | a run halts at a line or at a command; pry opens | the same, and this record adds none                                              |
| `--step`            | pause before each subprocess                     | the same. With row 18 a container process is a subprocess the gate pauses before |
| `--break`           | a line stop                                      | unchanged                                                                        |
| the trace log level | `-vvv`, and nothing else turns tracing on        | the same. With row 14 it logs each request to the container API                  |
| profile             | totals over a named region                       | unchanged. A process's duration is in its journal record                         |

A process that makes a layer is never called a step. It is a process, and what it makes
is a layer.

A failed process opens no stop of its own. A stop that exists for one verb is a tool
built alone, and a host subprocess that fails has none. ADR 0073's row 20 decides
whether a run stops where an error is raised, for every subprocess at once. Until then a
failed `container\layer` fails the run, and its error names the layout it ran over, the
exit status and, with row 12, the failed try that waits there.

### Every layer is a journal record, in the second slice

With row 13, `container\layer` and `image\assemble` emit one `journal.Record` of a new
kind, `layer`, for each layer they write or reuse. A reader that predates it keeps the
line, as ADR 0051 requires.

| key           | value                                                                                                     |
| ------------- | --------------------------------------------------------------------------------------------------------- |
| `layout`      | the layout written                                                                                        |
| `position`    | the layer's index in it                                                                                   |
| `source`      | `placed` or `process`                                                                                     |
| `diff_id`     | the layer's DiffID                                                                                        |
| `digest`      | the blob's digest                                                                                         |
| `size`        | the blob's bytes                                                                                          |
| `key`         | the process key; absent for a placed layer                                                                |
| `cache`       | `hit` or `miss`; absent for a placed layer                                                                |
| `reason`      | for a miss: `no entry`, `input differs`, `update charm` or `cache off`                                    |
| `differs`     | for `input differs`: the key inputs that differ from the nearest entry, such as `parent` or `mounts:/src` |
| `exit`        | the process's exit status                                                                                 |
| `duration_ms` | how long the process ran; 0 on a hit                                                                      |

- The nearest entry is the last one stored with the same `args` over the same parent,
  and failing that the same `args` over any parent. `differs` is the answer to "what
  invalidated it". `parent` means a layer below missed first, and that layer's own
  record says why.
- The process itself is an `exec` record and its output is `output` records, the kinds
  a host subprocess already writes. `magus query output <ref>` and the journal stream
  carry all three with no second path.
- The line the first slice prints for a hit or a miss is the same text, printed from
  the same struct: `layer 4 hit <key>` or
  `layer 4 miss <key>: input differs (mounts:/src)`.

### The words this design uses

magus keeps the words the OCI specs use and does not carry over a container tool's.

| word exposed                          | meaning here                                                         | why this word                                                                                             |
| ------------------------------------- | -------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------- |
| layer                                 | one changeset in an image: placed files, or what one process changed | image-spec's word, kept by ADR 0018. `container\layer` is named for what it returns, as `image\layout` is |
| layout                                | an OCI image layout on disk                                          | kept by ADR 0018; it is what every call takes and returns                                                 |
| base                                  | the layout an image starts from                                      | kept by ADR 0018                                                                                          |
| root filesystem                       | a layout's layers applied in order                                   | the image config's `rootfs`                                                                               |
| whiteout, opaque whiteout             | a layer entry that deletes a path, or every child of a directory     | image-spec's words; `ls` shows each as deleted paths                                                      |
| history, `created_by`                 | the config's record of what made each layer                          | image-spec's words                                                                                        |
| container                             | a running instance of an image                                       | ADR 0018 reserved it for this: "a Container is a running instance"                                        |
| container API                         | what answers at `container.api`                                      | the key's own name, from ADR 0003                                                                         |
| process, `args`, `env`, `cwd`, `user` | the one program a container runs                                     | runtime-spec's `process` object, with its `user` as `uid` and `gid`                                       |
| mount                                 | a read-only host directory a process sees                            | runtime-spec's `mounts`, with its `source` and `destination`                                              |
| persistent directory                  | a named directory kept between processes                             | it says what it is. No other sense in the glossary                                                        |
| network, `none`, `egress`             | what a process can reach                                             | plain words; two values                                                                                   |
| try, keep, drop                       | run a process; make its changes a layer; discard them                | plain verbs with no other sense in the glossary                                                           |
| promote                               | print the Buzz that rebuilds a layout                                | the owner's word for the act                                                                              |
| retained image                        | a disposable image the container API holds for a layout (row 19)     | it is retained, and the layout is the image                                                               |
| key, cache entry                      | what a kept layer is stored under                                    | [Cache](../glossary/cache.md), unchanged                                                                  |
| `--wrap`                              | how a typed line becomes an argv                                     | it says what happens to the line: wrapped in bash, or not wrapped                                         |
| REPL, pry                             | the Buzz prompt, and the same prompt at a stop                       | ADR 0073's, unchanged                                                                                     |
| stop, `--step`                        | a run halts and pry opens; pause before each subprocess              | ADR 0073's, unchanged                                                                                     |
| the trace log level                   | the log level `-vvv` sets                                            | ADR 0073's phrase, always in full                                                                         |
| journal, `layer` record               | the record of what ran, and one line of it per layer                 | ADR 0051's, with one more kind                                                                            |

| word omitted                                          | why                                                                                                                                              |
| ----------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------ |
| Dockerfile, instruction, `RUN`, `FROM`, `COPY`, `ADD` | refused by ADR 0018, and still refused: magus parses none and maps none                                                                          |
| stage, multi-stage                                    | a stage is a magus target (ADR 0018). `LayoutTree` names what the copy between stages does                                                       |
| build context                                         | there is none: a process sees its mounts, and a placement names its source                                                                       |
| squash, flatten                                       | three tools give "squash" three scopes, and "flatten" is in no spec. The act is a placement from a root filesystem                               |
| commit                                                | in container tools it means saving a container as an image with no recipe. `keep` always has the call's arguments. It also reads as a VCS commit |
| `exec`                                                | `docker exec` runs a second process in a running container, which this never does. The journal's `exec` kind keeps its own sense                 |
| runtime                                               | in the runtime-spec it is the program that starts a container, such as runc. magus talks to an API                                               |
| volume                                                | `image\Config.volumes` is the image config's field (**read**: `types/image/image.go`). A second sense in the next module is one too many         |
| working copy                                          | a VCS term in magus's own `vcs` module                                                                                                           |
| layer cache                                           | ADR 0018 refused the layer as a cache metaphor. The cache is magus's, and a kept layer is one entry in it                                        |
| cache mount, bind mount                               | BuildKit's and Docker's terms. The two things are a persistent directory and a mount                                                             |
| step, as a noun for a process or a layer              | `--step` pauses before a subprocess and `.step` leaves a stop by one line (ADR 0073). The unit here is a process                                 |
| line, as a flag                                       | a line stop is `--break FILE:LINE` (ADR 0073). The flag here is `--wrap`                                                                         |
| trace, alone                                          | [Trace](../glossary/trace.md) is the glossary's. Here it is always "the trace log level"                                                         |
| breakpoint on a layer, debug mode, build log          | a stop is at a line or a command, tracing is the log level, and the log is the journal                                                           |
| image REPL, build shell                               | there is one prompt. `.shell` is a shell in a container, and it is never where a layer is made                                                   |
| run                                                   | a [Run](../glossary/run.md) is one target executing, and `RUN` is the Dockerfile's                                                               |
| session                                               | a [Session](../glossary/session.md) is an agent host's conversation. The loop's state is the layout                                              |
| snapshot                                              | a [Snapshot](../glossary/snapshot.md) is one reading of live state                                                                               |
| engine                                                | the [Engine](../glossary/engine.md) is the Buzz interpreter. "Docker Engine API" appears only as that API's proper name                          |
| spec, manifest                                        | no new record takes either name: [Spec](../glossary/spec.md) and [Manifest](../glossary/manifest.md) already carry two senses each               |
| module, recipe, pipeline, builder                     | [Module](../glossary/module.md) is a Buzz module; the other three name nothing here                                                              |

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
  `assemble`. A process layer may hold whiteouts, hard links, extended attributes and
  any mode, and `libs/image` reads them.
- Under "What this API cannot express", the first three items become "an `image` call
  cannot; `container\layer` can". The fourth stands.
- The determinism claim covers placed layers. A process layer is recorded.
- The 2026-10-26 non-goals "in-image `RUN` / package install" and "Spec scaffolding
  generators" narrow: the first to the `image` module, the second to everything except
  `magus container promote`.
- The 2026-10-27 sentence "No program runs inside an image, and the module has no `run`"
  stands for `image`. "Running a finished image is a later decision" stands.
- Open question D6 is answered in part by `magus container ls` and the `layer` record.

ADR 0003:

- "expose a container API to Buzz" is struck from What magus never does, and the
  2026-10-23 amendment's "exposing no container API to Buzz" is superseded.
- "no read verb connects" gains: "`magus container ping` connects because a person asked
  it to, and `doctor` still does not."
- `internal/container` and `container.api` from decision E are built by this record for
  a second caller. The `--platform` relay stays on hold. The rest stands unchanged:
  magus chooses no container API, detects none, reads no `DOCKER_HOST` and no context
  store, tests no path, starts no VM, mounts no socket and runs nothing privileged.
- The label list gains `magus.try`, and the cleanup rule gains: "a container that
  carries `magus.try` is skipped."

ADR 0073 changes only when rows 17 and 18 are built, and then by amendment:

- Under "A stop": a process `container\layer` starts is a subprocess, and `--step`
  pauses before it.
- The dot-commands are listed as registered by a module, with `container`'s five.
- Nothing in its Decision is reversed, and its row 20 is left to it.

ADR 0051, with row 13: the list of kinds gains `layer`, with an accessor `Layer`.

Scope:

- Under "The line", "No container runtime" gains: "The `container` module and
  `magus container` need a container API, named in `container.api`. A workspace that
  imports neither never needs one."
- Under "The container question", one paragraph is added: `container\layer` builds image
  layers and is not isolation for targets. A target still runs on the host, and the
  sentence that magus offers a fixed environment "at no setting" stands.

### How the first slice is built

- The contract comes first, as stubs that compile: the records in `types/container`, the
  module declaration in the `std` package, the client interface in `internal/container`,
  and the signatures `libs/image` gains. Each stub has one failing test.
- No test in the first slice needs a container API. `internal/container/apitest` serves
  `load`, create, start, wait, logs, `changes`, `export` and remove on a unix socket in
  the test's temp directory, over an in-memory file tree, and a process is a Go function
  that edits that tree.
- The index, the process-layer writer, `LayoutTree` and the key are pure functions over
  bytes, tested with tar fixtures built in the test: a hard link, a
  `security.capability` attribute, mode 0000, a setuid file, a deleted file, a deleted
  directory, and a directory removed and made again.
- `go.mod` gains no module: the client is `net/http` with a unix dialer, as ADR 0003
  decided.
- Nothing in the first slice touches `internal/interp`, the journal or the command
  tree beyond the `--container-api` flag.

### Principles checked

- [No silent defaults](../design/judgment/no-silent-defaults.md): `network`, `cwd`,
  `user`, the socket and the wrap mode are required, and each refusal names the accepted
  values.
- [Told, never guessed](../design/judgment/told-never-guessed.md): nothing reads
  `DOCKER_HOST`, a context or the host's architecture, and `doctor` tests no path.
- [One source, every door](../design/principles/one-source-every-door.md): the prompt is
  `interp.Repl`, the stop is `interp.Pry`, and the record is the journal. The command
  line and the dot-commands call the same acts.
- [Sit next to the tools, never in front of them](../design/principles/sit-next-to-the-tools.md):
  the container API is the person's own, reached at the socket they named, and `ping`
  prints what answered.
- [Automation you can interrogate](../design/judgment/automation-you-can-interrogate.md):
  every hit and miss names its key and its reason, and `ls <layout> <n>` prints a
  layer's key inputs.
- [A cache is an accelerator, never a dependency](../design/principles/a-cache-is-an-accelerator.md):
  strained by a persistent directory, which can change a result and is outside the key.
  The record says so where the word is introduced.
- [Measured, not asserted](../design/principles/measured-not-asserted.md): the choice of
  export over the other two reads is argued from request counts and is not measured.
  Row 10 measures it before row 8 is called done.
- [Corrective competence](../design/judgment/corrective-competence.md): a process is an
  argv a person can run by hand in any container, and a layer is a tar they can list.
- [A file a person edits is YAML](../design/principles/a-file-a-person-edits-is-yaml.md)
  and [Behavior is code, facts are data](../design/principles/behavior-is-code-facts-are-data.md):
  `container.api` is YAML, the cache entries are JSON Lines, and the build is a Buzz
  function.
- [One vocabulary](../glossary/one-vocabulary-rule.md): the tables above.
- [What we do not build is the product](../design/principles/what-we-do-not-build.md):
  strained. This record builds something two earlier records refused, and the
  Alternatives list what is still refused.

## Alternatives

### A. A socket chain that announces its source

Read the config key, then `DOCKER_HOST`, then the active docker context, and print which
one answered. It needs no setup on a machine with one tool. Lost because the active
context moves when a second tool starts ([colima FAQ](https://colima.run/docs/faq/)), so
the announcement is one line among a compile's output on the day the persistent
directories go missing, and because it has magus parse Docker's context store. Reopen
with evidence that the one line of config stops people from starting.

### B. Drive the container tool's own builder

Send a generated Dockerfile to `POST /build`, or run buildah in the VM. The tool would
cache and write the layers. Lost because the layer bytes and the cache keys become the
tool's: a line is keyed by its text
([Docker, cache invalidation](https://docs.docker.com/build/cache/invalidation/)), no
endpoint answers why a line reran, and ADR 0018's refusal to generate or parse a
Dockerfile would fall with it. Reopen if row 10 shows that no read of a stopped
container gives a faithful layer.

### C. Re-encode the layer the container API writes

Save the container as an image, export that image, find its top layer and pass it
through magus's writer, which sorts entries and stamps Unix 0. The bytes would still be
magus's, and the whiteouts and opaque markers would be the overlay's own. Lost on what
it reads: every layer of the image for each kept layer, including bytes a later layer
hides, from a stream whose member order no API states, in a save format that differs by
tool. Not measured. Reopen, and prefer this, if row 10 shows the export dropping an
owner, a hard link or an extended attribute that the saved layer keeps.

### D. Read each changed path with its own request

`changes`, then `GET /containers/{id}/archive` per changed path. Lost because each call
returns a whole subtree, so a change under `/usr` reads all of `/usr`, the request count
grows with the change, and deletions would rest on the change list alone. Reopen never:
the export is one request for the same headers.

### E. One long-lived container with a shell inside

Keep one container for the whole loop and send each line to a shell in it, so `cd` and
`export` persist. Lost because the change list is then cumulative and cannot say which
line changed a file twice, and because state a shell carries is state no call shows.
Buildah runs each step as a fresh process for the same reason
([buildah-run](https://github.com/containers/buildah/blob/main/docs/buildah-run.1.md)).
Reopen only with a way to attribute each change to one line.

### F. Keep what a person did in an interactive shell

Open a shell, let the person work, and keep the result as a layer. Earthly's
`--interactive-keep` does this and records no text
([Earthfile reference](https://github.com/earthly/earthly/blob/docs-0.8/docs/earthfile/earthfile.md)).
Lost because the layer cannot be rebuilt and no script comes out. Row 20's shell
discards its changes. Reopen never: a layer with no record is the failure this design
exists to remove.

### G. A verb that merges layers in place

`image\squash`, with a flag for whether the base is included. Lost because the name has
three meanings across three tools (Context), a merge above a kept base must carry
whiteouts that `assemble` refuses to write, and `LayoutTree` reaches both results with a
placement. Reopen with an image that needs its base layers shared and its own layers
merged, and that picking paths cannot serve.

### H. Record the loop into a YAML file, or splice the Buzz file

A YAML list of processes that a target reads, appended by `keep`. Or `keep` edits the
magusfile. Lost because a YAML list of commands with keys is a build language in a data
file, which [Behavior is code, facts are data](../design/principles/behavior-is-code-facts-are-data.md)
rules out, and because a tool that rewrites a person's Buzz owns that file from then on.
The layout and the cache entries already hold the sequence, and `promote` prints it
once. Reopen if people keep rebuilding from the layout and never promote.

### I. One target per layer, on the target cache alone

Each process is a target, as ADR 0018's guide has each layer today, and no cache entry
is added. Lost because a target's key is the inputs its author declared, while
`container\layer` knows its inputs exactly: the parent digest, the arguments and the
mounts. A target that forgets a `readsFiles` line serves a stale layer. It also puts a
ten-layer image in ten functions. Reopen if the two caches are shown to disagree.

### J. Keep a retained image from the first slice

Save each stopped container as an image so the next process starts with no load. It is
row 19. Kept out of the first slice because a save with no config body takes the
container's own environment and command (Not verified), which puts an input outside the
key, and because a second copy of the image is a second thing to keep equal. The first
slice loads the layout and pays in bytes. Reopen when row 10 has measured the load and
checked the save.

### K. Writable host mounts

Mount the source tree read-write so an in-tree build works. Lost because the process
would write into the checkout, the layer would depend on files the export never holds,
and a shared directory is the slow path on every macOS tool
([OrbStack file sharing](https://docs.orbstack.dev/docker/file-sharing)). Sources that
must be written are placed as a layer with `image\assemble`. Reopen with a measured
build that neither a placed layer nor a persistent directory serves.

### L. Keep the times a process wrote

Leave each file's mtime as the process set it. Lost because ADR 0018 fixed every layer
entry at Unix 0, and because two keeps of one deterministic command would then differ
in digest. Reopen with a build tool shown to fail on equal times.

### M. Put everything in the `image` module

One module to learn. Lost because "Nothing in it runs a program" is the property that
lets `image` work with no container API, offline and in the sandbox, and a reader can no
longer tell from an import whether a magusfile needs a socket. Reopen if the split
confuses more people than it informs.

### N. magus starts its own Linux virtual machine

Nothing to install or name. Lost because ADR 0003 refuses to start or stop a VM, a VM
manager is a second product, and Apple's `container` serves no socket to build on
([technical overview](https://github.com/apple/container/blob/main/docs/technical-overview.md)).
Reopen when a tool with no daemon serves this API on macOS.

### O. A prompt of its own, where a bare line runs in the image

`magus container repl` as its own loop: type `make install` and it runs. Five fewer
characters per line than `.try`, and buildable tonight with no row of ADR 0073. Lost
because it is a fifth tool built alone: it needs its own reader, history and help, and
a bare line means Buzz at one prompt and a shell line at another. The one-shot commands
of row 12 give the loop without a prompt. Reopen if `.try` is shown to be what stops
people, and then as a mode of the one prompt.

### P. A stop for a failed container process

Under `--step`, open pry when a container process fails. Lost because a host subprocess
that fails opens none, so the stop would exist for one verb. ADR 0073's row 20 covers
every subprocess. Reopen there.

### Q. A doctor that finds the socket

Read `DOCKER_HOST`, the docker context and the known paths, and print each as a
candidate with the line to write. Lost because ADR 0003 refuses each of those reads by
name, and Alternative A lost partly on the same parsing. A fixed table of documented
paths costs the person one comparison. Reopen with the owner's ruling on question 1.

### R. A separate build log

Write each layer's hit, miss and reason to a file beside the layout. Lost because the
journal is the one record of what ran (ADR 0051), and `magus query output`, the stream
and the console already read it.

## Consequences

- The three images ADR 0018 sent back to a container engine are built by magus: one that
  runs a command at build time, one that installs packages, and one that removes a file
  its base holds.
- magus gains a dependency it refused twice. It is confined to one module and one
  command, and a workspace that imports neither never opens a socket.
- After the first slice a person has `container\layer` in a script and no way to try a
  process without keeping it. A wrong flag still costs only that process, since the
  layers under it are cache entries.
- Each process in the first slice waits for the whole layout to cross the socket. Row 19
  removes the wait, and row 10 says how long it is.
- `libs/image` gains entry kinds, an index and a second mode rule. A placed layer's
  rules do not move.
- The in-process API of row 3 is an assumption written as code. Row 10 is what makes it
  evidence.
- A layer from a process is not reproducible from its inputs, and the docs say so on the
  page that teaches `container\layer`.
- An env value never reaches an image, a registry or the journal. It is in one local
  cache line. A file a process writes from a secret is still in the layer, and row 23
  is the answer to that.
- A persistent directory can change a layer without changing its key.
- Cache entries use disk in the cache directory, and loaded images and persistent
  directories use disk in the container tool's VM. Until row 25 the guide gives the
  tool's own prune command.
- The loop at the prompt waits on three rows of ADR 0073 this record does not build.

## Open questions

Each records the decision above as its first option.

1. How the socket is found.
   - (a) A required `container.api`, and `doctor` prints a fixed table of documented
     paths. Decided above.
   - (b) The required key, and `doctor` also prints `DOCKER_HOST` and the paths that
     exist, which amends ADR 0003's "never a probe of known paths".
   - (c) A chain of the key, `DOCKER_HOST` and the docker context that prints its source.
2. The module and the command.
   - (a) A `container` module and `magus container`, with `image` left pure. Decided
     above.
   - (b) Everything under `image`.
   - (c) Another noun for both.
3. The verb that runs a process and writes a layer.
   - (a) `container\layer`, named for what it returns. Decided above.
   - (b) `container\exec`, matching `proc\exec` on the host, at the cost of reading as
     `docker exec`.
   - (c) `container\apply`.
4. The word for what answers at the socket.
   - (a) "container API", the key's name. Decided above.
   - (b) "runtime", as the old scope sentence has it.
   - (c) "container service".
5. The word for a directory kept between processes.
   - (a) "persistent directory", `PersistentDir`. Decided above.
   - (b) "volume", sharing a word with `image\Config.volumes`.
   - (c) "store".
6. The word for the image row 19 keeps in the container API.
   - (a) "retained image". Decided above.
   - (b) "working copy", sharing a word with the `vcs` module.
   - (c) "staged image".
7. What a typed line becomes, and the flag's name.
   - (a) `--wrap bash` or `--wrap none`, required. Decided above.
   - (b) `--line bash|argv`, sharing a word with a line stop.
   - (c) No flag: always an argv, and a person types `bash -c '...'` themselves.
8. How the trace level is named in this feature's docs.
   - (a) Always "the trace log level". Decided above.
   - (b) "trace", as ADR 0073's headings do.
9. How a process's changes are read.
   - (a) `changes` and one `export`, against the parent index. Decided above, pending
     row 10.
   - (b) Save the container as an image and re-encode its top layer.
10. The times in a process layer.
    - (a) Unix 0. Decided above.
    - (b) The times the process wrote.
    - (c) A time the call names, clamped as `SOURCE_DATE_EPOCH` is.
11. Where the kept sequence lives.
    - (a) In the layout and the cache entries, and `promote` prints Buzz once. Decided
      above.
    - (b) In a YAML file a target reads.
    - (c) `keep` splices the Buzz file.
12. A layout whose platform the container API emulates.
    - (a) Refused, until a `container.emulate` list is built. Decided above.
    - (b) Allowed, and line one says it is emulated.
13. The small image.
    - (a) `LayoutTree` only. Decided above.
    - (b) `LayoutTree`, and a verb that merges an image's own layers above a kept base.
14. How a line reaches the image at the prompt, once ADR 0073's rows are built.
    - (a) `.try <line>`, and a bare line stays Buzz. Decided above.
    - (b) A mode of the one prompt in which a bare line is a try.
    - (c) A prefix character, `! make install`.
15. Whether the loop waits for ADR 0073.
    - (a) Yes: one-shot commands in the second slice, the prompt after rows 7, 9 and 16.
      Decided above.
    - (b) Build those three rows of ADR 0073 first, as part of this work.
16. A persistent directory and the key.
    - (a) Outside the key, and the docs say what that risks. Decided above.
    - (b) No persistent directories until a way to key one exists.
17. Where the socket key lives. For the owner.
    - (a) `user.container.api`, in the user section of the config. Landed.
    - (b) A top-level `container.api`, with a workspace refusal in the loader, the key as
      this record first named it.

## Amendments

### 2026-12-09: the socket key landed as `user.container.api`

The decision text above is unchanged. Where it and this section differ, this section
describes what was built.

- The key is `user.container.api`, in the user section of the config, and not the
  top-level `container.api` that "The container API is named, never detected" and row 1
  name. The repository's user-only keys live in that section, and the loader refuses the
  section in a repository. **Not verified** here: this checkout holds no `container` key
  (`git grep -i 'container.api'` finds none under `internal` or `types`), so the landed
  change is not in the tree this amendment was written against.
- The key has no environment variable and no flag. `MAGUS_CONTAINER_API` and
  `--container-api`, named in row 1 and in "How the first slice is built", are not built.
- The config type became an inline struct, to stay under the conformance ceiling.
- Open question 17 puts the choice between the two keys to the owner.

### 2026-12-09: the owner's answers to the open questions

The person answered these on 2026-12-09. The decision text above is unchanged. Where it
and this section differ, this section holds.

- Question 7: `container\wrap(line, shell:)` returns an argv, and `container\Shell{path,
  dialect}` names the interpreter. Both fields are required and neither has a default.
  `container\Dialect` has four values, `posix`, `bash`, `mksh` and `zsh`: the guard's
  dialect names without `bats`. `posix` gives `[path, "-eu", "-c", line]`, because dash
  and BusyBox ash are not assumed to support `pipefail`. `bash`, `mksh` and `zsh` give
  `[path, "-euo", "pipefail", "-c", line]`. Any other interpreter is a plain argv.
  `container\bash` is removed.
- Question 6: a step whose process fails keeps its container and prints the container's
  id. That step's next run removes the container before it starts.
- Question 16: a persistent directory's path enters the key and its contents do not. The
  directory stays out of the layer.
- Question 10: times stay zeroed, option (a).
- Question 15: the loop waits for ADR 0073, option (a).
- Questions 9, 12 and 13 keep option (a).
- Question 17: the key stays `user.container.api`.
- Layer inspection calls what it shows "hidden bytes" and has no TUI in the first slice.
  Where a person reaches it waits on ADR 0076's open question 1, which replaces row 12's
  `container ls` and the describe nouns.
- Questions 2 and 3, the module and the verb names, stay open.

### 2026-12-09: the key is `user.container.socket`, and the module leaves the magus binary

- The socket key is renamed `user.container.socket`, replacing Question 17's answer.
  What a person types is a socket path, and `api` did not say so.
- An image is loaded with no `ref.name`, so the load moves no name an image already on
  the machine holds. A load answer that reports no image ID is refused, and nothing is
  removed by name.
- ADR 0076 decided its open question 1: a library's commands ship beside magus.
  `container\layer` and its socket key move out of the magus binary into that second
  program. The rows that build `container\layer` inside magus stand until it exists.
