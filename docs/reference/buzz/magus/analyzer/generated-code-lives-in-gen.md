---
title: magus/analyzer/generated-code-lives-in-gen module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/generated-code-lives-in-gen]
description: generated-code-lives-in-gen holds generated Go and Buzz under a gen/ directory and keeps hand-written code out.
tags: [magus/analyzer/generated-code-lives-in-gen, module, stdlib, magusfile]
---

# magus/analyzer/generated-code-lives-in-gen

generated-code-lives-in-gen holds generated Go and Buzz under a gen/ directory and keeps hand-written code out.

> **Naming convention:** import the module under its bare name (`import "magus/analyzer/generated-code-lives-in-gen"`), reach members with a backslash, and call methods in `camelCase`: `magus/analyzer/generated-code-lives-in-gen\someMethod`.

## Methods

### generatedcode

generatedcode is the analyzer over globs, by default reads().

**Signature:** `magus/analyzer/generated-code-lives-in-gen\generatedcode([globs]) -> analyzer\Analyzer`

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `globs`   | `[str]?` | yes      |             |

**Returns:** analyzer\Analyzer

### reads

**Signature:** `magus/analyzer/generated-code-lives-in-gen\reads() -> [str]`

**Returns:** [str]

### check

check judges files. Setting exempt maps a path to the reason it may break the rule; an

**Signature:** `magus/analyzer/generated-code-lives-in-gen\check(files, settings) -> [Finding]`

| Parameter  | Type        | Optional | Description |
| ---------- | ----------- | -------- | ----------- |
| `files`    | `[Path]`    |          |             |
| `settings` | `{str:any}` |          |             |

**Returns:** [Finding]

### exempted

exempted drops each finding exempt names, and reports each exempt entry that matched none.

**Signature:** `magus/analyzer/generated-code-lives-in-gen\exempted(found, exempt) -> [Finding]`

| Parameter | Type        | Optional | Description |
| --------- | ----------- | -------- | ----------- |
| `found`   | `[Finding]` |          |             |
| `exempt`  | `{str:any}` |          |             |

**Returns:** [Finding]

### outputGlobs

outputGlobs is every declared output glob, rooted at the workspace.

**Signature:** `magus/analyzer/generated-code-lives-in-gen\outputGlobs(graph) -> [str]`

| Parameter | Type                | Optional | Description |
| --------- | ------------------- | -------- | ----------- |
| `graph`   | `magus\TargetGraph` |          |             |

**Returns:** [str]

### judge

judge reports each generated file outside gen/ and each hand-written one inside it. It

**Signature:** `magus/analyzer/generated-code-lives-in-gen\judge(files, outputs) -> result\Result::<[Finding]>`

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `files`   | `[Path]` |          |             |
| `outputs` | `[str]`  |          |             |

**Returns:** result\Result::<[Finding]>

### boundToItsPackage

boundToItsPackage reports whether p cannot move to gen/. A Go test file shares its

**Signature:** `magus/analyzer/generated-code-lives-in-gen\boundToItsPackage(p) -> bool`

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `p`       | `str` |          |             |

**Returns:** bool

### underGen

underGen reports whether p sits inside a directory named gen.

**Signature:** `magus/analyzer/generated-code-lives-in-gen\underGen(p) -> bool`

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `p`       | `str` |          |             |

**Returns:** bool

### markerLine

markerLine is the line of the generated marker in src's leading comment, or 0.

**Signature:** `magus/analyzer/generated-code-lives-in-gen\markerLine(src) -> int`

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `src`     | `str` |          |             |

**Returns:** int

