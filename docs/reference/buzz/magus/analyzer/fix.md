---
title: magus/analyzer/fix module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/fix]
description: The fix module of the analyzer library.
tags: [magus/analyzer/fix, module, stdlib, magusfile]
---

# magus/analyzer/fix

The fix module of the analyzer library.

> **Naming convention:** import the module under its bare name (`import "magus/analyzer/fix"`), reach members with a backslash, and call methods in `camelCase`: `magus/analyzer/fix\someMethod`.

## Methods

### digest

digest stamps every edit against the original bytes of one file.

**Signature:** `magus/analyzer/fix\digest(source) -> str`

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `source`  | `str` |          |             |

**Returns:** str

### replace

replace derives both positions and the expected bytes from the same snapshot.

**Signature:** `magus/analyzer/fix\replace(path, source, start, stop, replacement) -> Edit?`

| Parameter     | Type  | Optional | Description |
| ------------- | ----- | -------- | ----------- |
| `path`        | `str` |          |             |
| `source`      | `str` |          |             |
| `start`       | `int` |          |             |
| `stop`        | `int` |          |             |
| `replacement` | `str` |          |             |

**Returns:** Edit?

