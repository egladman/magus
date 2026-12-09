---
title: Image layers
description: What a layer is, the two kinds magus writes (placed layers and process layers), the key a process layer is cached under, what invalidates it, how a layer deletes a file, and the terms magus uses and the Docker terms it leaves out.
tags: [oci, image, layer, container, cache, whiteout, key, concepts]
---

# Image layers

An image is a stack of layers on top of a small file of settings. This page explains
what is in a layer, how magus makes the two kinds, and why a build step is cached the way
it is. The doing is in
[Build an image one layer at a time](../guides/setup/build-an-image-one-layer-at-a-time.md).

> [!NOTE]
> The process layer and `container\layer` follow [ADR 0075](../decisions/0075-a-process-run-in-a-container-writes-one-image-layer.md),
> which is proposed and being built. The placed layer is built and shipped.

## What a layer is

A layer is a list of changes to a filesystem, stored as one compressed tar file (an
archive, like a zip). Each change is one of three things: a path added, a path replaced,
or a path deleted. An image is a stack of layers applied in order. The result of applying
all of them is the image's root filesystem, the files a program sees when it runs.

Two properties follow, and every surprise about images comes from one of them.

- Layers only add. A later layer can hide a file an earlier one holds, but the earlier
  layer's bytes stay in the image and ship with it.
- A layer is identified by the fingerprint (`sha256`) of its content. Two layers with
  equal bytes are one layer, which is how an image reuses what a base already holds.

An image also carries a config, a small JSON file of defaults: which program starts,
which user, which environment variables, and a history entry per layer saying what made
it.

## Two kinds of layer

| kind          | made by                      | holds                                    | run a program |
| ------------- | ---------------------------- | ---------------------------------------- | ------------- |
| placed layer  | `image\assemble`             | files and directories you name           | no            |
| process layer | `container\layer`            | what one program added, changed, deleted | yes           |

A placed layer says: put this file here. magus reads the files from your disk and writes
them into a layer. It needs no container and no network, and equal inputs give
byte-identical layers.

A process layer says: run this program, keep what it changed. magus starts a container
from the image so far, runs the program, and compares the container's files with the
image's. Every path that differs becomes the layer. Both kinds add exactly one layer per
call and write a new layout beside the old one; the old one is never edited.

The two compose. A script can place a source tree, compile it with a process layer, and
place the result onto a small base with
[`image\LayoutTree`](../guides/setup/assemble-oci-image.md#place-from-another-layout-with-layouttree).

## The key

A process layer is stored in magus's cache under a key. The key is the sha256 of these
inputs, written as one JSON object under the salt `container.layer/v1alpha1`:

- the manifest digest of the layout the program ran over
- `args`, `env`, `cwd`, `user` and `network`
- for each mount, its destination and a hash of its source tree's paths, modes and bytes
- for each persistent directory, its name and destination

A key names everything the program could read, so equal keys mean the program would see
the same thing. On a hit, `container\layer` links the stored layer into the new layout
and starts nothing. A hit and a miss each print a line naming the key.

### What invalidates it

Any input above changing gives a new key. The ones that surprise people:

- The layout below. Rebuild layer 1 and every layer above it misses, since each one's key
  holds the digest of the one beneath. The line says `parent`.
- A mount's contents. Edit one file in a mounted source tree and the layer that mounted it
  misses. A layer that did not mount it does not.
- The program's text. `make -j8` and `make -j4` are two keys, even though the result is
  the same. magus compares what you wrote, never what you meant.

### What does not

The clock, the host, the container tool's name, and the contents of a persistent
directory. The last is the one to be careful with: a persistent directory is not in a
layer, and only its name and destination are in the key, so what an earlier process left
in it can change what a later one writes and the cache cannot tell. Use it for content a
tool validates itself, such as a compiler cache.

A layer that used the network read something the key cannot see. It is stored under its
text, and it runs again under the `update` charm.

### Recorded, not reproduced

Building the same placed layer twice gives the same bytes. A process layer is recorded:
equal file changes give equal bytes, and the cache hands back the layer that was kept.
Run the same program twice and a file that embeds the time can differ. magus fixes every
file time in a layer at the Unix epoch, so times never decide a digest, but the content
of a file can.

## Whiteouts, and why delete does not shrink

A layer cannot remove bytes from the layer below it, so it deletes by adding a marker: a
whiteout. A whiteout for `/var/cache/apt` is an empty entry named `/var/cache/.wh.apt`.
When the layers are applied, the marker hides the path.

A second marker, an opaque whiteout, is an entry named `.wh..wh..opq` inside a directory.
It hides everything the layers below hold in that directory, and the directory's own new
contents show. It is what a process leaves when it removes a directory and makes it again.

Two consequences:

- Deleting does not shrink an image. `apt-get remove` in a later layer adds markers, and
  the files stay in the layer that wrote them. Every pull still downloads them. To ship
  less, place only the paths you want onto a smaller base with `image\LayoutTree`.
- A deletion belongs to the layer that made it. magus works out deletions by comparing
  the container's files with the image's. A path in the image and not in the container
  gets one whiteout, for the topmost deleted path, and none for its children.

A placed layer holds no whiteouts, and `image\assemble` refuses any path whose name starts
with `.wh.`. A process layer may hold them.

A process layer also holds what a placed layer does not: hard links (two names for one
file), extended attributes (extra labels on a file, such as a capability), the setuid bit,
and a file with mode 0000 (no permissions). Device nodes and named pipes are refused,
naming the path.

Five paths the container API writes itself never enter a layer: `/.dockerenv`,
`/etc/hosts`, `/etc/hostname`, `/etc/resolv.conf` and `/run/.containerenv`. A program that
writes one is told so.

A layout holds at most 125 layers. The next call is refused, and the error names
`image\LayoutTree`, which collapses a long stack to one.

## The terms magus uses

magus keeps the words the OCI specifications use.

| term                       | meaning                                                       | why this word                                                    |
| -------------------------- | ------------------------------------------------------------- | ---------------------------------------------------------------- |
| layer                      | one set of changes in an image: placed files, or a process's  | the image specification's word                                   |
| layout                     | an OCI image layout, a directory on disk holding an image     | what every call takes and returns                                |
| base                       | the layout an image starts from                               | kept from the `image` module                                     |
| root filesystem            | a layout's layers applied in order                            | the image config's `rootfs`                                      |
| whiteout, opaque whiteout  | a layer entry that deletes a path, or all of a directory's    | the image specification's words                                  |
| history, `created_by`      | the config's record of what made each layer                   | the image specification's words                                  |
| container                  | a running instance of an image                                | what it is                                                       |
| container API              | what answers at `user.container.api`                          | the key's own name                                               |
| process                    | the one program a container runs: `args`, `env`, `cwd`, `user`| the runtime specification's `process`                            |
| mount                      | a read-only host directory a process sees                     | the runtime specification's `mounts`                             |
| persistent directory       | a named directory kept between processes                      | it says what it is                                               |
| shell, dialect             | what `container\wrap` runs a line in, and its flag set        | plain words; the dialect names are the guard's                   |
| network, `none`, `egress`  | what a process can reach                                      | plain words, two values                                          |
| key, cache entry           | what a kept layer is stored under                             | the [cache](cache.md)'s own                                      |

## The Docker terms magus leaves out

Each is absent for a reason, not an oversight. If you know these words from another tool,
this is the translation.

| Docker term                               | in magus                                                               | why                                                                                                         |
| ----------------------------------------- | ---------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------- |
| Dockerfile, `FROM`, `RUN`, `COPY`, `ADD`  | a Buzz script: `image\pull`, `container\layer`, `image\assemble`       | magus parses no Dockerfile and maps no instruction to a call                                                |
| stage, multi-stage                        | a magus target, and `image\LayoutTree` for the copy between them       | a stage is a unit of work, which is what a target is. The copy needed its own name                          |
| build context                             | none: a process sees its `mounts`, a placement names its `source`      | there is no implicit directory sent to the builder                                                          |
| squash, flatten                           | place a root filesystem with `image\LayoutTree`                        | three tools give "squash" three scopes. Placing `/` onto `scratch` makes one layer, with none of the history |
| commit                                    | the layer `container\layer` writes                                     | in container tools it saves a container with no recipe. A magus layer always has its call                   |
| `exec`                                    | not used for a layer                                                   | `docker exec` runs a second program in a running container. magus never does                                |
| runtime                                   | container API                                                          | in the runtime specification it is the program that starts containers. magus talks to an API                |
| volume                                    | persistent directory, or the config's `volumes` field                  | the image config already uses the word                                                                      |
| bind mount, cache mount                   | mount, persistent directory                                            | two different things, named apart                                                                           |
| layer cache                               | the key and its cache entry                                            | magus's cache is the cache. A layer is one entry in it, never the metaphor for it                           |
| step                                      | process, layer                                                         | `--step` pauses before a subprocess. The unit here is one process                                           |

## Related

- [Build an image one layer at a time](../guides/setup/build-an-image-one-layer-at-a-time.md)
- [Name a container API](../guides/setup/name-a-container-api.md)
- [Assemble an OCI image with magus](../guides/setup/assemble-oci-image.md)
- [Cache model](cache.md)
- [ADR 0018](../decisions/0018-magus-assembles-oci-images.md)
- [ADR 0075](../decisions/0075-a-process-run-in-a-container-writes-one-image-layer.md)
