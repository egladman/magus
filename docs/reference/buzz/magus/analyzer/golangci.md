---
title: magus/analyzer/golangci module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/golangci]
description: golangci runs the Go passes through one golangci binary.
tags: [magus/analyzer/golangci, module, stdlib, magusfile]
---

# magus/analyzer/golangci

golangci runs the Go passes through one golangci binary.

> **Naming convention:** import the module under its bare name (`import "magus/analyzer/golangci"`), reach members with a backslash, and call methods in `camelCase`: `magus/analyzer/golangci\someMethod`.

## Methods

### run

run is the findings of passes over projects, the roots of the projects whose Go the

**Signature:** `magus/analyzer/golangci\run(passes, projects) -> [finding\Finding]`

| Parameter  | Type                  | Optional | Description |
| ---------- | --------------------- | -------- | ----------- |
| `passes`   | `[analyzer\Analyzer]` |          |             |
| `projects` | `[str]`               |          |             |

**Returns:** [finding\Finding]

