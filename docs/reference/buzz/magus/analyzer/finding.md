---
title: magus/analyzer/finding module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/finding]
description: finding is what an analyzer reports and how the runner prints it.
tags: [magus/analyzer/finding, module, stdlib, magusfile]
---

# magus/analyzer/finding

finding is what an analyzer reports and how the runner prints it.

> **Naming convention:** import the module under its bare name (`import "magus/analyzer/finding"`), reach members with a backslash, and call methods in `camelCase`: `magus/analyzer/finding\someMethod`.

## Methods

### render

render is f as two or more lines: `path:line:col: message [analyzer]`, then the

**Signature:** `magus/analyzer/finding\render(f) -> str`

| Parameter | Type      | Optional | Description |
| --------- | --------- | -------- | ----------- |
| `f`       | `Finding` |          |             |

**Returns:** str

