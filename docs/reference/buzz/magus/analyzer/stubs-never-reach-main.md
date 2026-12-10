---
title: magus/analyzer/stubs-never-reach-main module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/stubs-never-reach-main]
description: "stubs-never-reach-main refuses a function whose whole body is its spell's stub body."
tags: [magus/analyzer/stubs-never-reach-main, module, stdlib, magusfile]
---

# magus/analyzer/stubs-never-reach-main

stubs-never-reach-main refuses a function whose whole body is its spell's stub body.

> **Naming convention:** import the module under its bare name (`import "magus/analyzer/stubs-never-reach-main"`), reach members with a backslash, and call methods in `camelCase`: `magus/analyzer/stubs-never-reach-main\someMethod`.

## Methods

### stubs

stubs is the analyzer for spells, the workspace's loaded ones. It reads every extension

**Signature:** `magus/analyzer/stubs-never-reach-main\stubs(spells) -> analyzer\Analyzer`

| Parameter | Type            | Optional | Description |
| --------- | --------------- | -------- | ----------- |
| `spells`  | `[magus\Spell]` |          |             |

**Returns:** analyzer\Analyzer

### suffixes

suffixes maps each extension of a spell that declares a stub body to that body's syntax.

**Signature:** `magus/analyzer/stubs-never-reach-main\suffixes(spells) -> {str:magus\StubSyntax}`

| Parameter | Type            | Optional | Description |
| --------- | --------------- | -------- | ----------- |
| `spells`  | `[magus\Spell]` |          |             |

**Returns:** {str:magus\StubSyntax}

### exempt

exempt: tests and fixtures hold stub text on purpose, to prove something rejects it. The

**Signature:** `magus/analyzer/stubs-never-reach-main\exempt(p) -> bool`

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `p`       | `str` |          |             |

**Returns:** bool

### judge

judge is each stub body src holds as a function's whole body, a file at path.

**Signature:** `magus/analyzer/stubs-never-reach-main\judge(path, src, style, template) -> [finding\Finding]`

| Parameter  | Type  | Optional | Description |
| ---------- | ----- | -------- | ----------- |
| `path`     | `str` |          |             |
| `src`      | `str` |          |             |
| `style`    | `str` |          |             |
| `template` | `str` |          |             |

**Returns:** [finding\Finding]

### bodyPattern

bodyPattern is the regex for a stub body template: its text escaped, whitespace of any

**Signature:** `magus/analyzer/stubs-never-reach-main\bodyPattern(template) -> str`

| Parameter  | Type  | Optional | Description |
| ---------- | ----- | -------- | ----------- |
| `template` | `str` |          |             |

**Returns:** str

