---
title: disk module
generated_from: reference/buzz/
aliases: [modules/disk]
description: Observe free space and reclaim declared caches and finished worktrees.
tags: [disk, module, stdlib, magusfile]
---

# disk

Observe free space and reclaim declared caches and finished worktrees.

> **Naming convention:** import the module under its full path (`import "magus/io" as disk`), reach members with a backslash, and call methods in `camelCase`: `disk\someMethod`.

## Methods

### status

Current usage of the filesystem holding the working directory, without recording a sample.

**Signature:** `disk\status() -> result\Result::<DiskUsage>` - [source](https://github.com/egladman/magus/blob/main/std/disk.go)

**Returns:** map[string]any

### history

Latest records in append order, up to 1440. A missing history is empty. A malformed record fails the read.

**Signature:** `disk\history([limit]) -> result\Result::<[DiskSample]>` - [source](https://github.com/egladman/magus/blob/main/std/disk.go)

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `limit`   | `int` | yes      |             |

**Returns:** any

### plan

Rank worktrees and agent branches by reclaimable space and explain every protection. keepRecentMs protects recent trees. For caches, keepWithinMs is a positive whole number of hours.

**Signature:** `disk\plan(opts) -> result\Result::<DiskPlan>` - [source](https://github.com/egladman/magus/blob/main/std/disk.go)

| Parameter | Type             | Optional | Description |
| --------- | ---------------- | -------- | ----------- |
| `opts`    | `map[string]any` |          |             |

**Returns:** map[string]any

### apply

Apply an intact preview from this process. Recheck eligibility, identity and holders before removal and report each outcome.

**Signature:** `disk\apply(plan) -> result\Result::<DiskPlan>` - [source](https://github.com/egladman/magus/blob/main/std/disk.go)

| Parameter | Type             | Optional | Description |
| --------- | ---------------- | -------- | ----------- |
| `plan`    | `map[string]any` |          |             |

**Returns:** map[string]any

### render

Format a preview or result as a headline and rows without scanning again.

**Signature:** `disk\render(plan) -> []string` - [source](https://github.com/egladman/magus/blob/main/std/disk.go)

| Parameter | Type             | Optional | Description |
| --------- | ---------------- | -------- | ----------- |
| `plan`    | `map[string]any` |          |             |

**Returns:** []string

### tick

Sample and perform at most one nine-minute reclaim chunk. Set force for a direct request regardless of sampling interval and pressure.

**Signature:** `disk\tick([opts]) -> result\Result::<DiskTickReport>` - [source](https://github.com/egladman/magus/blob/main/std/disk.go)

| Parameter | Type             | Optional | Description |
| --------- | ---------------- | -------- | ----------- |
| `opts`    | `map[string]any` | yes      |             |

**Returns:** map[string]any

### pending

Check the one-minute scheduling floor. When due, consume the latest unsaid notice under the store lock. An empty line means nothing to announce.

**Signature:** `disk\pending() -> result\Result::<DiskPending>` - [source](https://github.com/egladman/magus/blob/main/std/disk.go)

**Returns:** map[string]any

