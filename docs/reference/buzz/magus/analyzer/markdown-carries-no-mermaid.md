---
title: magus/analyzer/markdown-carries-no-mermaid module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/markdown-carries-no-mermaid]
description: markdown-carries-no-mermaid refuses a mermaid fence in markdown.
tags: [magus/analyzer/markdown-carries-no-mermaid, module, stdlib, magusfile]
---

# magus/analyzer/markdown-carries-no-mermaid

markdown-carries-no-mermaid refuses a mermaid fence in markdown.

> **Naming convention:** import the module under its bare name (`import "magus/analyzer/markdown-carries-no-mermaid"`), reach members with a backslash, and call methods in `camelCase`: `magus/analyzer/markdown-carries-no-mermaid\someMethod`.

## Methods

### nomermaid

nomermaid is the analyzer over reads, by default every markdown file.

**Signature:** `magus/analyzer/markdown-carries-no-mermaid\nomermaid([reads]) -> analyzer\Analyzer`

| Parameter | Type    | Optional | Description |
| --------- | ------- | -------- | ----------- |
| `reads`   | `[str]` | yes      |             |

**Returns:** analyzer\Analyzer

### check

**Signature:** `magus/analyzer/markdown-carries-no-mermaid\check(files) -> [Finding]`

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `files`   | `[Path]` |          |             |

**Returns:** [Finding]

