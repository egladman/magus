---
title: magus/analyzer/adapter module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/adapter]
description: The adapter module of the analyzer library.
tags: [magus/analyzer/adapter, module, stdlib, magusfile]
---

# magus/analyzer/adapter

The adapter module of the analyzer library.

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

