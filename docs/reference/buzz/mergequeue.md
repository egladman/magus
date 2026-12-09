---
title: mergequeue module
generated_from: reference/buzz/
aliases: [modules/mergequeue]
description: "Validate a merge queue plan: build each change's candidate, stacked, and gate it with a magus target."
tags: [mergequeue, module, stdlib, magusfile]
---

# mergequeue

Validate a merge queue plan: build each change's candidate, stacked, and gate it with a magus target.

> **Naming convention:** import the module under its bare name (`import "mergequeue"`), reach members with a backslash, and call methods in `camelCase`: `mergequeue\someMethod`.

## Methods

### validate

Build every candidate plan names, gate each with `magus run <target>` in its sandboxed box, and return one verdict per decided change. target must name a target of the workspace; a typo fails before any candidate is built. The value is the verdicts; a run that could not judge, or an unknown target, is the error.

**Signature:** `mergequeue\validate(plan, target) -> result\Result::<[CandidateVerdict]>` - [source](https://github.com/egladman/magus/blob/main/std/queue.go)

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `plan`    | `string` |          |             |
| `target`  | `string` |          |             |

**Returns:** any

