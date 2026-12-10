---
title: container module
generated_from: reference/buzz/
aliases: [modules/container]
description: "Run one process in a container made from an image layout, and write a new layout holding one more layer: the paths that process changed."
tags: [container, module, stdlib, magusfile]
---

# container

Run one process in a container made from an image layout, and write a new layout holding one more layer: the paths that process changed. The container API is the one user.container.socket names; nothing is detected.

> **Naming convention:** import the module under its bare name (`import "container"`), reach members with a backslash, and call methods in `camelCase`: `container\someMethod`.

## Methods

### layer

Run process in a container made from the layout at layout, and write a layout at to holding one more layer. The layer is kept only when the process exits 0 and no mount changed while it ran. A kept layer is a cache entry under a key of layout's manifest digest, the process, network, mounts and persistent directories: a hit starts no process, and an egress process runs again only under the update charm. Mounts are read-only workspace directories named relative to the workspace root. A persistent directory is kept between processes and stays out of the layer; its path enters the key and its contents do not.

**Signature:** `container\layer(layout, to, process, network, [mounts], [persistentDirs]) -> Layout` - [source](https://github.com/egladman/magus/blob/main/std/container.go)

| Parameter        | Type             | Optional | Description |
| ---------------- | ---------------- | -------- | ----------- |
| `layout`         | `string`         |          |             |
| `to`             | `string`         |          |             |
| `process`        | `map[string]any` |          |             |
| `network`        | `string`         |          |             |
| `mounts`         | `any`            | yes      |             |
| `persistentDirs` | `any`            | yes      |             |

**Returns:** map[string]any

### wrap

The argv that runs line in shell with strict flags. posix gives [path, "-eu", "-c", line]; bash, mksh and zsh give [path, "-euo", "pipefail", "-c", line]. posix gets -eu alone because dash and busybox ash support for pipefail is not assumed. Both shell fields are required; any other interpreter is a plain argv in process.args. The flags are in the argv, so they are in the layer's history entry too.

**Signature:** `container\wrap(line, shell) -> []string` - [source](https://github.com/egladman/magus/blob/main/std/container.go)

| Parameter | Type             | Optional | Description |
| --------- | ---------------- | -------- | ----------- |
| `line`    | `string`         |          |             |
| `shell`   | `map[string]any` |          |             |

**Returns:** []string

