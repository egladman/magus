---
title: magus/analyzer/analyzer module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/analyzer]
description: The analyzer module of the analyzer library.
tags: [magus/analyzer/analyzer, module, stdlib, magusfile]
---

# magus/analyzer/analyzer

The analyzer module of the analyzer library.

> **Naming convention:** import the module under its bare name (`import "magus/analyzer/analyzer"`), reach members with a backslash, and call methods in `camelCase`: `magus/analyzer/analyzer\someMethod`.

## Methods

### check

check declares an analyzer whose judge is the Buzz function run.

**Signature:** `magus/analyzer/analyzer\check(name, tier, fix, source, files, run, reach) -> Analyzer`

| Parameter | Type                                 | Optional | Description |
| --------- | ------------------------------------ | -------- | ----------- |
| `name`    | `str`                                |          |             |
| `tier`    | `Tier`                               |          |             |
| `fix`     | `str`                                |          |             |
| `source`  | `str`                                |          |             |
| `files`   | `[str]`                              |          |             |
| `run`     | `fun(input:Input)>[finding\Finding]` |          |             |
| `reach`   | `Reach`                              |          |             |

**Returns:** Analyzer

### declined

declined records that a workspace does not run a, for reason.

**Signature:** `magus/analyzer/analyzer\declined(a, reason) -> Declined`

| Parameter | Type       | Optional | Description |
| --------- | ---------- | -------- | ----------- |
| `a`       | `Analyzer` |          |             |
| `reason`  | `str`      |          |             |

**Returns:** Declined

### listed

listed is every analyzer plan runs, use before own.

**Signature:** `magus/analyzer/analyzer\listed(plan) -> [Analyzer]`

| Parameter | Type   | Optional | Description |
| --------- | ------ | -------- | ----------- |
| `plan`    | `Plan` |          |             |

**Returns:** [Analyzer]

