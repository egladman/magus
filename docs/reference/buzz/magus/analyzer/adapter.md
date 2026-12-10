---
title: magus/analyzer/adapter module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/adapter]
description: "adapter declares a rule written to the magus/lint shape, a reads() list and a check(files: [Path]) returning magus/lint findings, as an analyzer."
tags: [magus/analyzer/adapter, module, stdlib, magusfile]
---

# magus/analyzer/adapter

adapter declares a rule written to the magus/lint shape, a reads() list and a check(files: [Path]) returning magus/lint findings, as an analyzer.

> **Naming convention:** import the module under its bare name (`import "magus/analyzer/adapter"`), reach members with a backslash, and call methods in `camelCase`: `magus/analyzer/adapter\someMethod`.

## Methods

### rule

rule is the analyzer the magus/lint rule name declares in source. It reaches the

**Signature:** `magus/analyzer/adapter\rule(name, tier, fix, source, reads, check) -> analyzer\Analyzer`

| Parameter | Type                          | Optional | Description |
| --------- | ----------------------------- | -------- | ----------- |
| `name`    | `str`                         |          |             |
| `tier`    | `analyzer\Tier`               |          |             |
| `fix`     | `str`                         |          |             |
| `source`  | `str`                         |          |             |
| `reads`   | `[str]`                       |          |             |
| `check`   | `fun(files:[Path])>[Finding]` |          |             |

**Returns:** analyzer\Analyzer

### configured

configured is rule for a check that also reads its analyzers.yaml settings block, which

**Signature:** `magus/analyzer/adapter\configured(name, tier, fix, source, reads, check) -> analyzer\Analyzer`

| Parameter | Type                                             | Optional | Description |
| --------- | ------------------------------------------------ | -------- | ----------- |
| `name`    | `str`                                            |          |             |
| `tier`    | `analyzer\Tier`                                  |          |             |
| `fix`     | `str`                                            |          |             |
| `source`  | `str`                                            |          |             |
| `reads`   | `[str]`                                          |          |             |
| `check`   | `fun(files:[Path],settings:{str:any})>[Finding]` |          |             |

**Returns:** analyzer\Analyzer

### paths

paths is files as the magus/lint Path a rule reads them through.

**Signature:** `magus/analyzer/adapter\paths(files) -> [Path]`

| Parameter | Type    | Optional | Description |
| --------- | ------- | -------- | ----------- |
| `files`   | `[str]` |          |             |

**Returns:** [Path]

### converted

converted is each magus/lint finding as an analyzer finding. Its rule is dropped:

**Signature:** `magus/analyzer/adapter\converted(found) -> [finding\Finding]`

| Parameter | Type        | Optional | Description |
| --------- | ----------- | -------- | ----------- |
| `found`   | `[Finding]` |          |             |

**Returns:** [finding\Finding]

