---
title: magus/analyzer/analyzer module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/analyzer]
description: "analyzer is the record every analyzer is declared with, and the plan a workspace's analyzers.buzz hands the runner."
tags: [magus/analyzer/analyzer, module, stdlib, magusfile]
---

# magus/analyzer/analyzer

analyzer is the record every analyzer is declared with, and the plan a workspace's analyzers.buzz hands the runner.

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

### goPass

goPass declares a project-scoped Go analyzer. All passes see the same Go files.

**Signature:** `magus/analyzer/analyzer\goPass(name, source, fix) -> Analyzer`

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `name`    | `str` |          |             |
| `source`  | `str` |          |             |
| `fix`     | `str` |          |             |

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

