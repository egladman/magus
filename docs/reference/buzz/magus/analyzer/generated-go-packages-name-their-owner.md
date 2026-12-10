---
title: magus/analyzer/generated-go-packages-name-their-owner module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/generated-go-packages-name-their-owner]
description: generated-go-packages-name-their-owner holds every Go package under a gen/ directory to a clause of its own.
tags: [magus/analyzer/generated-go-packages-name-their-owner, module, stdlib, magusfile]
---

# magus/analyzer/generated-go-packages-name-their-owner

generated-go-packages-name-their-owner holds every Go package under a gen/ directory to a clause of its own.

> **Naming convention:** import the module under its bare name (`import "magus/analyzer/generated-go-packages-name-their-owner"`), reach members with a backslash, and call methods in `camelCase`: `magus/analyzer/generated-go-packages-name-their-owner\someMethod`.

## Methods

### generatedpackages

generatedpackages is the analyzer over globs, by default reads(). The rule asks the

**Signature:** `magus/analyzer/generated-go-packages-name-their-owner\generatedpackages([globs]) -> analyzer\Analyzer`

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `globs`   | `[str]?` | yes      |             |

**Returns:** analyzer\Analyzer

### reads

**Signature:** `magus/analyzer/generated-go-packages-name-their-owner\reads() -> [str]`

**Returns:** [str]

### check

**Signature:** `magus/analyzer/generated-go-packages-name-their-owner\check(files) -> [Finding]`

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `files`   | `[Path]` |          |             |

**Returns:** [Finding]

### inspect

inspect reads the package clause dir's Go files declare, or null when it holds none.

**Signature:** `magus/analyzer/generated-go-packages-name-their-owner\inspect(dir) -> result\Result::<GeneratedPackage?>`

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `dir`     | `str` |          |             |

**Returns:** result\Result::<GeneratedPackage?>

### packageClause

packageClause is the name a Go file's package clause declares, without a _test suffix.

**Signature:** `magus/analyzer/generated-go-packages-name-their-owner\packageClause(src) -> str`

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `src`     | `str` |          |             |

**Returns:** str

### judge

judge reports each package whose clause is shared by convention, and a mockery double

**Signature:** `magus/analyzer/generated-go-packages-name-their-owner\judge(pkgs) -> [Finding]`

| Parameter | Type                 | Optional | Description |
| --------- | -------------------- | -------- | ----------- |
| `pkgs`    | `[GeneratedPackage]` |          |             |

**Returns:** [Finding]

