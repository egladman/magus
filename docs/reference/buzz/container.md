---
title: container module
generated_from: reference/buzz/
aliases: [modules/container]
description: "Run one process in a container made from an image layout, and write a new layout holding one more layer: the paths that process changed."
tags: [container, module, stdlib, magusfile]
---

# container

Run one process in a container made from an image layout, and write a new layout holding one more layer: the paths that process changed. The container API is the one user.container.api names; nothing is detected.

> **Naming convention:** import the module under its bare name (`import "container"`), reach members with a backslash, and call methods in `camelCase`: `container\someMethod`.

## Methods

### layer

Run process in a container made from the layout at layout, and write a layout at to holding one more layer. The layer is kept only when the process exits 0 and no mount changed while it ran. A kept layer is a cache entry under a key of layout's manifest digest, the process, network, mounts and persistent directories: a hit starts no process, and an egress process runs again only under the update charm. Mounts are read-only workspace directories named relative to the workspace root. A persistent directory is kept between processes and is in neither the layer nor the key.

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

### bash

The argv that runs script under bash with strict flags: ["/bin/bash", "-euo", "pipefail", "-c", script]. The flags are in the argv, so they are in the layer's history entry too.

**Signature:** `container\bash(script) -> []string` - [source](https://github.com/egladman/magus/blob/main/std/container.go)

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `script`  | `string` |          |             |

**Returns:** []string

