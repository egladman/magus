---
title: Assemble an OCI image with magus
description: Build OCI images as magus targets. Each stage, layer, platform, index and push is a target; the image module places files those targets wrote into an OCI Image Layout, and pulls and pushes layouts.
tags:
  [
    oci,
    image,
    assemble,
    layout,
    layer,
    container image,
    scratch,
    multi-arch,
    index,
    referrers,
    sbom,
    provenance,
  ]
aliases: [setup/assemble-oci-image]
---

# Assemble an OCI image with magus

The `image` module writes [OCI Image Layouts](https://github.com/opencontainers/image-spec/blob/main/image-layout.md):
a directory holding one Image Manifest or Image Index, its config and its layers. It
places files a target already wrote and runs nothing. A program that must run at build
time, such as a compiler or a package manager, runs through `container\layer`, which
writes one layer of what the program changed. [Build an image one layer at a time](build-an-image-one-layer-at-a-time.md)
walks through it, and [Image layers](../../concepts/image-layers.md) explains both kinds
of layer.

The Buzz reference is [`image`](../../reference/buzz/image.md), the decision record
[ADR 0018](../../decisions/0018-magus-assembles-oci-images.md), and the worked examples
[`std/examples/image/`](https://github.com/egladman/magus/tree/main/std/examples/image/).

## The shape: everything is a target

```text
build_amd64 ──> image_amd64 ─┐
                             ├─> image_index ──> image_push   (skip_cache)
build_arm64 ──> image_arm64 ─┘
```

- **A stage is a target.** A compile, a codegen, an asset bundle: a target with literal
  `readsFiles` and `writesFiles` that runs the tool on the host.
- **A layer is a target.** `image\assemble` adds at most one layer. Several layers are
  several targets, each taking the previous target's layout as its `base`, so each
  caches on its own inputs: a source edit reruns the top layer, never the dependency
  layer below it.
- **A platform is a target**, and an **index** is a target that `ctx.needs` every
  platform target and calls `image\assembleIndex`. The platform targets run in
  parallel; fibers would not, since a host call blocks its fiber's thread.
- **A push is a `skip_cache` target**: it reads a credential and writes to a registry.

A tool that would edit the image filesystem (`useradd`, `update-ca-certificates`) can be
replaced by a target that writes its output: `/etc/passwd` is a file Buzz writes. A tool
whose result is not a file you can write, such as a package manager, runs in a process
layer. That needs a container API named in `user.container.socket`; see
[Name a container API](name-a-container-api.md). The `image` module itself never needs one.

## Place from another layout with `LayoutTree`

An image that compiles software holds the compilers, headers and package indexes the
build needed. The image to ship holds a small base and the few directories the build
produced. `image\LayoutTree` is the placement that copies from one to the other: it reads
a directory out of another layout's files and places it in the new image.

```buzz
image\assemble(image\Spec{
    base = "out/image/runtime",
    platform = platform,
    layoutTrees = [image\LayoutTree{ layout = built, source = "/usr/local/db", path = "/usr/local/db" }],
    config = config,
}, layout: "out/image/database");
```

- `layout` is a layout you already have, usually the result of a `container\layer` call.
  `source` is an absolute path in that layout's files, and `path` is where the entries go
  in the new image. `"/"` as `path` places them at the root.
- Each entry keeps the mode, owner and link it had. A `Tree` takes a `modePolicy`, since a
  host directory's modes belong to the host. An image's modes are already portable, so a
  `LayoutTree` has none. Mode 0000 and the setuid bit are kept.
- Nothing is extracted to your disk, so a case-insensitive macOS volume and your own user
  never touch the result.
- A hard link whose target lies outside `source` is refused, naming both paths.
- `include` and `exclude` filter as they do for a `Tree`.

This one placement covers both things people squash images for. Placing chosen paths onto
a slim base gives a small image. Placing `/` onto `scratch` gives one layer holding the
whole root filesystem, with no whiteouts and none of the build's history. `assemble` still
adds one layer and writes no whiteout. No call merges layers in place.

The walkthrough is
[Build an image one layer at a time](build-an-image-one-layer-at-a-time.md#step-5-ship-a-small-image).

### A stage that runs on the host

A compile that does not need a container is still a target, and an image target needs it:

- **Stages in one project.** The image target `ctx.needs` the stage and lists the stage's
  **sources** in `readsFiles`, never the stage's output. In one project, listing another
  target's output trips [MGS4010](../../reference/codes/race/MGS4010.md) and the target
  never caches; listing nothing replays a stale image after a source edit. The run test
  `TestStageInOneProjectCachesAndRekeysOnItsSource` pins both halves.
- **Stages in other projects.** A stage owned by another team or toolchain lives in its
  own project. A cross-project `ctx.needs(server.build)` finishes before the image
  target starts, so the stage's declared output is a plain input of the image target.

## Specs

```buzz
image\assemble(image\Spec{
    scratch = true,                       // or base = "<layout dir>"; exactly one
    platform = image\Platform{ os = image\OS.linux, architecture = image\Architecture.amd64 },
    files = [image\File{ source = "out/app", path = "/app", mode = fs\mode("0755") }],
    trees = [image\Tree{ source = "out/rootfs", path = "/",
        modePolicy = image\ModePolicy.fixed, symlinks = image\SymlinkPolicy.refuse }],
    directories = [image\Directory{ path = "/tmp", mode = fs\mode("1777") }],
    config = image\Config{ user = "65532:65532", entrypoint = ["/app"] },
}, layout: "out/image/linux-amd64");
```

- Every closed set is an enum, and every enum starts with an unset case that is
  refused: an omitted platform is an error, never linux/amd64.
- `fs\mode` takes octal (`"0755"`) or ls notation (`"rwxr-xr-x"`); mode 0 is refused.
- A `Tree` places the **contents** of `source` at `path`. Include and exclude filter
  files; a pattern that matches a directory, such as `exclude = ["etc/ssl"]`, covers
  every file below it. A bad pattern is refused up front, and a tree whose filters
  leave no file is refused with its patterns named. `*` stops at a slash, so
  `**/*.conf` reaches nested files and `*.conf` does not. `modePolicy` is `fixed`
  (0644) or `executableBit` (0755 when the host owner-execute bit is set); a tree
  where no file has that bit is refused, since every file would ship 0644. There is
  no "keep host mode", which depends on the umask.
- `Config` follows the image-spec config field for field. A null field inherits the
  base's value and an empty list clears it; `env` and `labels` merge by key.
- On scratch, parents no entry places are written as root 0755. Over a base none are:
  an upper directory entry would replace the base's mode and owner.
- Over a base, the manifest carries `org.opencontainers.image.base.digest`, and
  `base.name` when the base came from `image\pull`. Both name the platform manifest the
  image is built over, never the index the pull was pinned to.
- Config members the image-spec types do not model, such as a base's `Healthcheck` or
  `Shell`, are carried over from the base config unchanged.
- A base in Docker's media types is written back as OCI: its layers keep their bytes and
  take the OCI type image-spec names as their equal. A base with a non-distributable
  layer, or a layer type magus does not know, is refused.
- A path whose name starts with `.wh.` is refused, from a `File` or a `Tree` alike: in a
  layer it is a whiteout, which deletes the base's path of that name.
- Every path resolves against the magusfile's directory and goes through the sandbox.

## See what an image contains before you build it

`image\layout(spec)` lists every entry of the new layer before anything is written:
path, kind, mode, owner, size, mtime and the Spec item that placed it.

```buzz
final plan = image\layout(spec);
foreach (e in plan.added!.entries) {
    std\print("{e.mode} {e.uid}:{e.gid} {e.path} <- {e.origin}");
}
```

It is the list `image\assemble` writes, not a second computation, so `assemble`'s
`added.entries` is the same list with digests beside it. It reads the spec's host
files and never opens the base. Over a base, no parent directories appear: the
base or the unpacker supplies them. `magus run <target> --dry-run` returns the same
value from `image\assemble`. A tree an upstream target has not written yet fails
the dry run, naming the missing source.

## Registries

- `image\pull(reference, platform:, layout:, auth:)` with a `name@sha256:<hex>`
  reference is content-addressed, so a target that pulls caches like any other. A
  tag-only reference is refused outside the `update` charm: a tag can name new bytes
  tomorrow. The pull copies what the registry serves as is, Docker's media types
  included; a non-distributable layer is described and not fetched.
- `docker.io/<namespace>/<name>` and `index.docker.io/...` go to `registry-1.docker.io`,
  the host that serves Docker Hub's API. An official image is `docker.io/library/<name>`;
  a one-segment Docker Hub name is refused with that spelling, never completed for you.
- `image\push(layout, repository:, tags:, auth:)` uploads only blobs the registry
  lacks, eight at a time, hashing each once while it uploads, and returns `reference`,
  the `repository@digest` a signer or a deploy consumes.
- A registry's error body is reported by its codes (`MANIFEST_UNKNOWN`, `DENIED`,
  `TOOMANYREQUESTS`). A `429` whose `Retry-After` is at most a minute is retried, up to
  three times; a longer one fails at once and says how long to wait. A `Warning: 299`
  header is logged.
- `auth` is an `image\RegistryAuth` whose password is a `Secret`, never a bare string.

## SBOM, provenance and referrers

`image\writeSBOM` and `image\writeProvenance` write deterministic documents (SPDX 2.3;
in-toto Statement v1 with SLSA v1 provenance) naming the image by digest. Provenance adds
each base digest to its resolved dependencies. `image\attachReferrers` writes a **new**
layout with the image and one OCI 1.1 referrer per document, `subject` set and the empty
config descriptor; the subject layout is never edited. `image\push` pushes the referrers
after the image. A registry that answers a referrer's push without `OCI-Subject` has no
Referrers API, so the push also lists the referrer in the subject's `sha256-<hex>` tag
index, the fallback the distribution spec defines; `cosign`, `oras discover` and
`trivy` find it either way. In Go, `oci.Client.Referrers` reads them back the same two
ways.

## Reading a layout back

`image\open(layout, name:)` returns the image whose `org.opencontainers.image.ref.name`
is `name`, the referrers whose `subject` is that image, and for a single-platform image
its platform, config and layers. An image is an `index.json` entry with no subject; with
no `name` the layout must hold exactly one, and a layout holding several (as skopeo or
oras write them) needs the name. Entries of a media type magus does not read are passed
over. Each descriptor's `digest.string()` is the OCI form, `sha256:<hex>`, and its
`mediaType` and `artifactType` are strings, so a base or referrer of any type reads
back; `image\MediaType` names the ones magus writes. In Go, `Layout.Manifests` lists
the platform manifests and `Layout.Manifest(ctx, platform)` reads one.

## What this cannot express

`image\assemble` runs nothing, so a program at build time goes to `container\layer`. These
are what neither call does:

| Not here                                     | Instead                                                                                                                                                                    |
| -------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| A writable host mount for a build            | A mount is read-only. Place the sources as a layer with `image\assemble`, or write into the image.                                                                         |
| Cache or SSH mounts as such                  | A persistent directory keeps a cache between processes. An SSH agent or secret is not passed into a process, and a secret a program writes into a file stays in the layer. |
| Running a finished image                     | Not decided: `container\layer` makes layers, and a container it starts lasts for one program.                                                                              |
| A device node or named pipe in a layer       | Refused, naming the path.                                                                                                                                                  |
| A layout the container API runs by emulation | Refused. Pull a base for the architecture the container API runs.                                                                                                          |
| Parsing a Dockerfile                         | A Buzz script. [ADR 0018](../../decisions/0018-magus-assembles-oci-images.md) refuses to read one.                                                                         |
| Windows images                               | Not yet: platforms are linux/amd64 (variant v1, v2 or v3) and linux/arm64.                                                                                                 |

### Not built yet

[ADR 0075](../../decisions/0075-a-process-run-in-a-container-writes-one-image-layer.md)
plans these, and none works today:

- `magus container try`, `keep` and `drop`, to run one process and look at what it
  changed before keeping it as a layer.
- `magus container ls` and `promote`, to list a layout's layers and print the script that
  rebuilds it.
- The prompt commands (`.try`, `.keep`, `.drop`, `.ls`, `.back`), which wait on
  [ADR 0073](../../decisions/0073-buzz-debugging-is-one-stop-loop.md).
- A `layer` record in the journal.

## Related

- [Build an image one layer at a time](build-an-image-one-layer-at-a-time.md)
- [Name a container API](name-a-container-api.md)
- [Image layers](../../concepts/image-layers.md)
- [Run magus from a container image](container-image.md)
- [ADR 0018](../../decisions/0018-magus-assembles-oci-images.md)
