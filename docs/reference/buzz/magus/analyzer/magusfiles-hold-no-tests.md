---
title: magus/analyzer/magusfiles-hold-no-tests module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/magusfiles-hold-no-tests]
description: "magusfiles-hold-no-tests refuses a `test \"...\" {` block in a magusfile, or in any file its globs name."
tags: [magus/analyzer/magusfiles-hold-no-tests, module, stdlib, magusfile]
---

# magus/analyzer/magusfiles-hold-no-tests

magusfiles-hold-no-tests refuses a `test "..." {` block in a magusfile, or in any file its globs name.

> **Naming convention:** import the module under its bare name (`import "magus/analyzer/magusfiles-hold-no-tests"`), reach members with a backslash, and call methods in `camelCase`: `magus/analyzer/magusfiles-hold-no-tests\someMethod`.

## Methods

### magusfiles

magusfiles is the analyzer over globs, by default reads().

**Signature:** `magus/analyzer/magusfiles-hold-no-tests\magusfiles([globs]) -> analyzer\Analyzer`

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `globs`   | `[str]?` | yes      |             |

**Returns:** analyzer\Analyzer

### reads

**Signature:** `magus/analyzer/magusfiles-hold-no-tests\reads() -> [str]`

**Returns:** [str]

### check

**Signature:** `magus/analyzer/magusfiles-hold-no-tests\check(files) -> [Finding]`

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `files`   | `[Path]` |          |             |

**Returns:** [Finding]

