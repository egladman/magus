---
title: magus/analyzer/testdata-holds-no-code module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/testdata-holds-no-code]
description: testdata reports a source file under a testdata folder, unless the project says it reads that language as its input.
tags: [magus/analyzer/testdata-holds-no-code, module, stdlib, magusfile]
---

# magus/analyzer/testdata-holds-no-code

testdata reports a source file under a testdata folder, unless the project says it reads that language as its input.

> **Naming convention:** import the module under its bare name (`import "magus/analyzer/testdata-holds-no-code"`), reach members with a backslash, and call methods in `camelCase`: `magus/analyzer/testdata-holds-no-code\someMethod`.

## Methods

### entries

entries reads settings.input. A mistake in it is an error, never an entry left out.

**Signature:** `magus/analyzer/testdata-holds-no-code\entries(settings) -> result\Result::<[Entry]>`

| Parameter  | Type        | Optional | Description |
| ---------- | ----------- | -------- | ----------- |
| `settings` | `{str:any}` |          |             |

**Returns:** result\Result::<[Entry]>

### isTest

isTest reports whether a file is named the way a test runner looks for tests.

**Signature:** `magus/analyzer/testdata-holds-no-code\isTest(file) -> bool`

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `file`    | `str` |          |             |

**Returns:** bool

### judge

judge reports on files under testdata, named from the project's root. source reads one.

**Signature:** `magus/analyzer/testdata-holds-no-code\judge(files, allowed, source) -> [finding\Finding]`

| Parameter | Type                                 | Optional | Description |
| --------- | ------------------------------------ | -------- | ----------- |
| `files`   | `[str]`                              |          |             |
| `allowed` | `[Entry]`                            |          |             |
| `source`  | `fun(file:str)>result\Result::<str>` |          |             |

**Returns:** [finding\Finding]

### check

check judges one project's files by its own settings, whose folders start at its root.

**Signature:** `magus/analyzer/testdata-holds-no-code\check(input) -> [finding\Finding]`

| Parameter | Type             | Optional | Description |
| --------- | ---------------- | -------- | ----------- |
| `input`   | `analyzer\Input` |          |             |

**Returns:** [finding\Finding]

### testdata

testdata is the analyzer over files. One glob covers every language, since a glob that

**Signature:** `magus/analyzer/testdata-holds-no-code\testdata([files]) -> analyzer\Analyzer`

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `files`   | `[str]?` | yes      |             |

**Returns:** analyzer\Analyzer

