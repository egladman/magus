---
title: magus/analyzer/package-install-targets-never-replay module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/package-install-targets-never-replay]
description: A cache hit on a fresh checkout leaves node_modules empty.
tags: [magus/analyzer/package-install-targets-never-replay, module, stdlib, magusfile]
---

# magus/analyzer/package-install-targets-never-replay

A cache hit on a fresh checkout leaves node_modules empty.

> **Naming convention:** import the module under its bare name (`import "magus/analyzer/package-install-targets-never-replay"`), reach members with a backslash, and call methods in `camelCase`: `magus/analyzer/package-install-targets-never-replay\someMethod`.

## Methods

### installs

installs is the analyzer over globs, by default reads().

**Signature:** `magus/analyzer/package-install-targets-never-replay\installs([globs]) -> analyzer\Analyzer`

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `globs`   | `[str]?` | yes      |             |

**Returns:** analyzer\Analyzer

### reads

**Signature:** `magus/analyzer/package-install-targets-never-replay\reads() -> [str]`

**Returns:** [str]

### check

**Signature:** `magus/analyzer/package-install-targets-never-replay\check(files) -> [Finding]`

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `files`   | `[Path]` |          |             |

**Returns:** [Finding]

### findings

findings grades each install target; sources holds each magusfile's text, keyed by

**Signature:** `magus/analyzer/package-install-targets-never-replay\findings(targets, sources) -> [Finding]`

| Parameter | Type              | Optional | Description |
| --------- | ----------------- | -------- | ----------- |
| `targets` | `[InstallTarget]` |          |             |
| `sources` | `{str:str}`       |          |             |

**Returns:** [Finding]

