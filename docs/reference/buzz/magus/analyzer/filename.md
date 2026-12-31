---
title: magus/analyzer/filename module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/filename]
description: "filename checks each language's subject and ordered suffixes in a project."
tags: [magus/analyzer/filename, module, stdlib, magusfile]
---

# magus/analyzer/filename

filename checks each language's subject and ordered suffixes in a project.

> **Naming convention:** import the module under its bare name (`import "magus/analyzer/filename"`), reach members with a backslash, and call methods in `camelCase`: `magus/analyzer/filename\someMethod`.

## Methods

### subject

subject consumes one optional marker per slot from right to left.

**Signature:** `magus/analyzer/filename\subject(stem, suffixes) -> str`

| Parameter  | Type      | Optional | Description |
| ---------- | --------- | -------- | ----------- |
| `stem`     | `str`     |          |             |
| `suffixes` | `[[str]]` |          |             |

**Returns:** str

### check

**Signature:** `magus/analyzer/filename\check(input) -> [finding\Finding]`

| Parameter | Type             | Optional | Description |
| --------- | ---------------- | -------- | ----------- |
| `input`   | `analyzer\Input` |          |             |

**Returns:** [finding\Finding]

### patterns

**Signature:** `magus/analyzer/filename\patterns([files]) -> analyzer\Analyzer`

| Parameter | Type    | Optional | Description |
| --------- | ------- | -------- | ----------- |
| `files`   | `[str]` | yes      |             |

**Returns:** analyzer\Analyzer

