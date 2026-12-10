---
title: magus/analyzer/package-manifests-carry-no-scripts module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/package-manifests-carry-no-scripts]
description: "package-manifests-carry-no-scripts refuses a \"scripts\" key in any package.json."
tags: [magus/analyzer/package-manifests-carry-no-scripts, module, stdlib, magusfile]
---

# magus/analyzer/package-manifests-carry-no-scripts

package-manifests-carry-no-scripts refuses a "scripts" key in any package.json.

> **Naming convention:** import the module under its bare name (`import "magus/analyzer/package-manifests-carry-no-scripts"`), reach members with a backslash, and call methods in `camelCase`: `magus/analyzer/package-manifests-carry-no-scripts\someMethod`.

## Methods

### manifests

manifests is the analyzer over globs, by default reads().

**Signature:** `magus/analyzer/package-manifests-carry-no-scripts\manifests([globs]) -> analyzer\Analyzer`

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `globs`   | `[str]?` | yes      |             |

**Returns:** analyzer\Analyzer

### reads

**Signature:** `magus/analyzer/package-manifests-carry-no-scripts\reads() -> [str]`

**Returns:** [str]

### check

**Signature:** `magus/analyzer/package-manifests-carry-no-scripts\check(files) -> [Finding]`

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `files`   | `[Path]` |          |             |

**Returns:** [Finding]

