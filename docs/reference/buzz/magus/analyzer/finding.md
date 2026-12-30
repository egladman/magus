---
title: magus/analyzer/finding module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/finding]
description: The finding module of the analyzer library.
tags: [magus/analyzer/finding, module, stdlib, magusfile]
---

# magus/analyzer/finding

The finding module of the analyzer library.

> **Naming convention:** import the module under its bare name (`import "magus/analyzer/finding"`), reach members with a backslash, and call methods in `camelCase`: `magus/analyzer/finding\someMethod`.

## Methods

### render

render is f as two or more lines: `path:line:col: message [analyzer]`, then the

**Signature:** `magus/analyzer/finding\render(f) -> str`

| Parameter | Type      | Optional | Description |
| --------- | --------- | -------- | ----------- |
| `f`       | `Finding` |          |             |

**Returns:** str

