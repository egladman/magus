---
title: magus/analyzer/lockfiles-are-sorted module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/lockfiles-are-sorted]
description: lockfiles-are-sorted holds every line-per-entry .lock file to byte order.
tags: [magus/analyzer/lockfiles-are-sorted, module, stdlib, magusfile]
---

# magus/analyzer/lockfiles-are-sorted

lockfiles-are-sorted holds every line-per-entry .lock file to byte order.

> **Naming convention:** import the module under its bare name (`import "magus/analyzer/lockfiles-are-sorted"`), reach members with a backslash, and call methods in `camelCase`: `magus/analyzer/lockfiles-are-sorted\someMethod`.

## Methods

### lockfiles

lockfiles is the analyzer over reads, by default every .lock file.

**Signature:** `magus/analyzer/lockfiles-are-sorted\lockfiles([reads]) -> analyzer\Analyzer`

| Parameter | Type    | Optional | Description |
| --------- | ------- | -------- | ----------- |
| `reads`   | `[str]` | yes      |             |

**Returns:** analyzer\Analyzer

### encoderOrdered

encoderOrdered is the encoder-ordered setting, lockfile path to reason.

**Signature:** `magus/analyzer/lockfiles-are-sorted\encoderOrdered(settings) -> {str:str}`

| Parameter  | Type        | Optional | Description |
| ---------- | ----------- | -------- | ----------- |
| `settings` | `{str:any}` |          |             |

**Returns:** {str:str}

### check

**Signature:** `magus/analyzer/lockfiles-are-sorted\check(files, settings) -> [Finding]`

| Parameter  | Type        | Optional | Description |
| ---------- | ----------- | -------- | ----------- |
| `files`    | `[Path]`    |          |             |
| `settings` | `{str:any}` |          |             |

**Returns:** [Finding]

