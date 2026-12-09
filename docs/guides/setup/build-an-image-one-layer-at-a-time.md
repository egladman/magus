---
title: Build an image one layer at a time
description: Compile a database and its extensions from source inside a pinned base image, one process and one layer at a time, then ship a small image. Shows what each layer holds, what invalidates it, and how a cache hit and miss read.
tags: [oci, image, container, layer, cache, llvm, build, guide, macos]
---

# Build an image one layer at a time

This guide builds an image that needs commands run at build time: it installs a compiler
toolchain, compiles a database from source, then compiles that database's extensions. The
compile takes minutes, so the point of the guide is what happens when you change one line
and build again.

You end with two things: a layout that holds every build tool (large, kept for
iterating) and a small image that holds only the database (the one you ship).

> [!IMPORTANT]
> This guide follows [ADR 0075](../../decisions/0075-a-process-run-in-a-container-writes-one-image-layer.md),
> which is proposed. The `container` module is being built to that record, so the call
> shapes and messages below are the record's. The commands for trying one process before
> keeping it (`magus container try`, `keep`, `drop`) and the prompt that runs them are
> not built yet. Until they are, the loop is the one in this guide: edit the script, run
> it, read what each layer did. [What is not built yet](#what-is-not-built-yet) lists the
> rest.

## Before you start

- A Linux container API that magus can reach, named in your user config. Docker Desktop,
  colima, podman machine, OrbStack and Lima all work, and
  [Name a container API](name-a-container-api.md) sets one up in one line. Without it,
  every call below refuses and names the key.
- A project with a `magusfile.buzz`. The examples are targets in it.
- [Image layers](../../concepts/image-layers.md) explains the words used here. Read it
  first if "layer" is new to you; this guide stays on the doing.

If you have never written a Dockerfile, you do not need one. magus does not read them.
You write a Buzz script, and each call runs one program and keeps what it changed.

## What one call does

```buzz
container\layer(base, to: "out/image/toolchain", process: process, network: network)
```

`container\layer` takes an image layout and does four things:

1. Starts a container from that image on your container API. A container is a running
   copy of an image.
2. Runs one program in it and waits for it to finish.
3. Works out which files the program added, changed or deleted.
4. Writes a new layout in the `to:` directory that holds the old image plus one more
   layer: those files.

The call returns the new layout, so the next call starts where this one ended. The
container is a throwaway. What survives is the layer.

## Step 1: pin a base

A base is the image you start from. magus takes a base only as a layout on disk, and
`image\pull` writes one. Pin it by digest, the `sha256:` fingerprint of one exact image,
because a tag such as `latest` can name different bytes tomorrow, and a build whose
starting point moves cannot be cached.

```buzz
import "magus";
import "image";
import "container";

final PLATFORM = image\Platform{ os = image\OS.linux, architecture = image\Architecture.arm64 };
final BUILD_BASE = "docker.io/library/debian@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef";
final RUNTIME_BASE = "docker.io/library/debian@sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210";
```

The platform is the machine type the image is for. On an Apple silicon Mac that is
`arm64`. magus never guesses it from your machine: you name it, and the container API
must run it natively.
[Name a container API](name-a-container-api.md#platform-and-emulation) covers the refusal
you get otherwise.

## Step 2: layer one, the toolchain

Everything goes in one target, because each call returns a layout the next call takes.

```buzz
export fun database_image(ctx: magus\Context, args: [str]) > void !> any {
    ctx.readsFiles(["vendor/db/**", "vendor/ext/**"]);
    ctx.writesFiles(["out/image/**"]);

    final base = image\pull(BUILD_BASE, platform: PLATFORM, layout: "out/image/base");
    final root = container\User{ uid = 0, gid = 0 };
    final bash = container\Shell{ path = "/bin/bash", dialect = container\Dialect.bash };

    final toolchain = container\layer(base, to: "out/image/toolchain",
        process: container\Process{
            args = container\wrap("apt-get update && apt-get install -y --no-install-recommends clang-19 llvm-19-dev make", shell: bash),
            cwd = "/",
            user = root,
        },
        network: container\Network.egress);
    // layers two and three, and the small image, follow
}
```

Read the call for what it states, because magus assumes nothing it does not read here:

- `args` is the program and its arguments, as a list. No shell runs unless the list names
  one. `container\wrap(line, shell: bash)` builds the list
  `/bin/bash -euo pipefail -c <line>`, so the line stops at the first failed command.
  Without `pipefail`, a shell reports only the status of the last command in a pipe, and
  `a | b` succeeds when `a` fails and `b` does not.
- `container\Shell` names the shell's path in the image and its dialect, and both are
  required. `bash`, `mksh` and `zsh` get `-euo pipefail`. `posix` gets `-eu` alone,
  because dash and BusyBox ash are not assumed to support `pipefail`. Any other
  interpreter goes in `args` as a plain list.
- `cwd`, the directory the program starts in, and `user` are required. They are not read
  from the image, so two calls never differ by a value the call does not show. User `0`
  is root, which installing packages needs.
- `network` is required: `egress` lets the program reach the internet, `none` gives it no
  network at all. Neither is the default. Leave it out and the call refuses:

  ```text
  container: network is required: name none or egress
  ```

This layer downloads packages, so it says `egress`.

### What this layer holds

The layer holds only what the install wrote: the compiler under `/usr/lib/llvm-19`,
headers, `make`, and the package manager's own bookkeeping under `/var/lib/dpkg` and
`/var/lib/apt`. The base's files are not repeated. The layer is one compressed tar file of
those paths, stored once, and the image is the base's layers followed by this one.

### What invalidates it, and what does not

The layer's cache key is a fingerprint of everything that could change its contents:

- the digest of the layout it ran over (the base, here)
- the program's `args`, `env`, `cwd` and `user`
- `network`
- each mount's destination and a hash of the files in it
- each persistent directory's name and destination

Change any one and the layer is built again. Nothing else counts. Your clock, your
machine and which container tool you use are not in the key, so switching from colima to
Docker Desktop rebuilds nothing.

The first run prints a miss:

```text
layer 1 miss <key>: no entry
```

The second prints a hit and starts nothing:

```text
layer 1 hit <key>
```

On a hit magus links the stored layer into the new layout. No container starts and no
package downloads. The target itself is cached too: when no file it reads changed, the
whole body is skipped and no layer line prints at all. The layer lines appear when the
target runs, and the layer cache decides which of its layers run again.

> [!WARNING]
> A layer that used the network (`egress`) read something the key cannot see: the package
> index on the day it ran. A hit serves the stored layer even after the packages have
> moved on. To fetch again, run the target under the `update` charm:
> `magus run <target>:update`. With `MAGUS_OFFLINE` set, a hit is served and a miss on an
> `egress` layer refuses.

## Step 3: layer two, compile the database

```buzz
    final database = container\layer(toolchain, to: "out/image/database",
        process: container\Process{
            args = container\wrap("cd /src && ./configure --prefix=/usr/local/db --with-llvm && make -j8 && make install", shell: bash),
            env = {"CC": "clang-19", "CXX": "clang++-19"},
            cwd = "/",
            user = root,
        },
        network: container\Network.none,
        mounts: [container\Mount{ source = "vendor/db", destination = "/src" }],
        persistentDirs: [container\PersistentDir{ name = "ccache", destination = "/root/.cache/ccache" }]);
```

Three things are new:

- `network: container\Network.none`. The sources are mounted in, so the compile needs no
  network, and `none` turns that into a check. A build that quietly downloads something
  fails here, where you can see it.
- `mounts` makes the host directory `vendor/db` visible at `/src`, read-only. A mount is
  a window, not a copy: nothing under `/src` ends up in the layer unless the program
  copies it elsewhere, as `make install` copies the built files into `/usr/local/db`.
  magus hashes the directory into the key, so editing a source file rebuilds this layer.
- `persistentDirs` keeps `/root/.cache/ccache` between runs, so a rebuild after a small
  source edit reuses most compiled objects. Its contents are the one input the key cannot
  see;
  [Persistent directories](#persistent-directories-speed-up-the-build-and-hide-an-input)
  says what that costs.

### Reading the layer lines after an edit

Change one source file under `vendor/db` and run the target again. The toolchain layer did
not read that directory, so it hits. The compile layer did, so it misses, and the line
says why:

```text
layer 1 hit <key>
layer 2 miss <key>: input differs (mounts:/src)
```

`mounts:/src` is the key input that changed. The values you can meet after `input
differs`:

| shown                    | what changed                                        |
| ------------------------ | --------------------------------------------------- |
| `args`                   | the program or its arguments                        |
| `env`                    | an environment variable's name or value             |
| `cwd`, `user`, `network` | that field                                          |
| `mounts:<destination>`   | the files under that mount                          |
| `parent`                 | a layer below missed, so this one cannot match      |

`parent` is the one to understand. Layers stack, so if layer 1 is rebuilt, layer 2 started
from different bytes and rebuilds as well. Its line says `parent`, and layer 1's line says
what changed first. Read misses from the lowest layer up.

A miss gives one of four reasons: `no entry` (never built), `input differs`,
`update charm` (you asked for a fresh run) and `cache off`.

## Step 4: layer three, the extensions

```buzz
    final extensions = container\layer(database, to: "out/image/extensions",
        process: container\Process{
            args = container\wrap("make -C /ext PG_CONFIG=/usr/local/db/bin/db-config install", shell: bash),
            env = {"CC": "clang-19"},
            cwd = "/",
            user = root,
        },
        network: container\Network.none,
        mounts: [container\Mount{ source = "vendor/ext", destination = "/ext" }],
        persistentDirs: [container\PersistentDir{ name = "ccache", destination = "/root/.cache/ccache" }]);
```

This is why layers are worth having. An extension that needs a different flag changes
this third layer only. The first two hit and only this process runs again: the toolchain
install and the database compile cost nothing.

A layer is the unit of cache and the unit of failure. A program that exits with a
non-zero status fails the run, and the error names the layout it ran over and the exit
status. The layers below stay cached, so the next run starts at the layer that failed.
Put slow, stable work low in the stack and the thing you are still adjusting at the top.

### What breaks, and how to read it

| you see                                                          | cause and fix                                                                                                                                                                  |
| ---------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `container: network is required: name none or egress`            | The call has no `network:` argument. Name one.                                                                                                                                 |
| `Temporary failure resolving` in a process's output, then a failure | The layer says `none` and runs a package manager or `git clone`. Make it `egress`, or mount what it fetches.                                                              |
| a miss on a layer you did not touch, `input differs (parent)`    | A layer below it missed. Read the lowest miss in the output.                                                                                                                   |
| a hit that serves stale packages                                 | An `egress` layer is served from the cache. Run the target under the `update` charm.                                                                                           |
| a compile that passes on your machine and fails here             | The program sees only the image, its mounts and its persistent directories. A file it needs from your checkout must be a `mounts` entry.                                       |
| the same sources give different results                          | A persistent directory held something stale. Delete it and rebuild.                                                                                                            |

## Step 5: ship a small image

`extensions` holds the compilers, headers and package indexes you needed to build. The
database needs none of them to run. Ship a different image: a small runtime base plus only
the directory the build produced.

```buzz
    _ = image\pull(RUNTIME_BASE, platform: PLATFORM, layout: "out/image/runtime");

    _ = image\assemble(image\Spec{
        base = "out/image/runtime",
        platform = PLATFORM,
        layoutTrees = [image\LayoutTree{ layout = extensions, source = "/usr/local/db", path = "/usr/local/db" }],
        config = image\Config{ entrypoint = ["/usr/local/db/bin/db-server"] },
    }, layout: "out/image/database");
```

`image\LayoutTree` reads the directory `source` from the files of another layout, here the
finished build, and places them at `path` in the new image. Each file keeps the mode,
owner and symlink it had, since an image's modes are already portable. Dockerfiles call
this a second stage that copies files out of the first. Here it is one named placement,
and the build's history does not come along.

Two refusals to know:

- A hard link whose target lies outside `source` is refused, naming both paths. A hard
  link is a second name for one file, and copying one name without the other would leave
  two unrelated files. Widen `source` to include the target.
- A `source` that does not exist in the layout fails, naming the path. Check it for a
  typo against what `make install` wrote.

### Why not delete the build tools in a later layer

You can run `apt-get remove` in a fourth layer, and the image will not shrink. A layer
only adds a note that says "this path is deleted". The bytes stay in the layer that wrote
them, and every pull downloads them. Placing chosen paths onto a small base is the way to
a small image.
[Image layers](../../concepts/image-layers.md#whiteouts-and-why-delete-does-not-shrink)
covers the mechanism.

## Persistent directories speed up the build and hide an input

The contents of a persistent directory, such as the compiler cache above, are the one
input the key cannot see. Its name and destination are in the key, and what is in it is
not. What an earlier process left in it can change what a later one writes, and the cache
treats the layer as if the directory were empty.

Use it for content that checks itself, such as a compiler cache keyed by source hashes: a
stale entry is never used, because its hash no longer matches. Do not use it for a
directory a program trusts blindly. If a result looks wrong, delete the directory with
your container tool and build again. Each one carries the labels `magus.workspace` and
`magus.use`, which find it.

## The layers are recorded, not reproduced

A placed layer, the kind `image\assemble` makes from files, is byte-identical for equal
inputs. A process layer is narrower: equal file changes give equal bytes, and the cache
hands back the layer that was kept. A program that stamps the time into a file can
produce a different layer when the key misses.

An environment variable's value is stored in one local cache line and never in an image, a
registry or the journal, which hold the program's arguments and only the variable's
name. A file a program writes from a secret is still in the layer. Do not pass a secret to
a layer.

## What is not built yet

ADR 0075 plans each of these, and none works today:

- `magus container try`, `keep` and `drop`: run a process and look at what it did before
  deciding to keep it. Today every call keeps its layer, and a wrong flag costs one
  process because the layers below are cached.
- `magus container ls` and `promote`: list a layout's layers and print the script that
  rebuilds it.
- The `layer` journal record. Today a hit or a miss is a printed line.
- The prompt commands (`.try`, `.keep`, `.drop`, `.ls`, `.back`), which wait on parts of
  [ADR 0073](../../decisions/0073-buzz-debugging-is-one-stop-loop.md) that are not built.
- Device nodes and named pipes in a layer, platform emulation, and sharing layers between
  machines.

## Related

- [Image layers](../../concepts/image-layers.md)
- [Name a container API](name-a-container-api.md)
- [Assemble an OCI image with magus](assemble-oci-image.md)
- [ADR 0075](../../decisions/0075-a-process-run-in-a-container-writes-one-image-layer.md)
