---
title: checkout module
generated_from: reference/buzz/
aliases: [modules/checkout]
description: "Every checkout the repository registers: who made it, the live jobs using it, and what stops magus removing it."
tags: [checkout, module, stdlib, magusfile]
---

# checkout

Every checkout the repository registers: who made it, the live jobs using it, and what stops magus removing it.

> **Naming convention:** import the module under its full path (`import "magus/checkout"`), reach members with a backslash, and call methods in `camelCase`: `checkout\someMethod`.

## Methods

### list

Read the record of each checkout, the primary one first. paths selects some by directory and fails on one no checkout holds. measure fills kib.

**Signature:** `checkout\list([opts]) -> result\Result::<[Checkout]>` - [source](https://github.com/egladman/magus/blob/main/std/checkout.go)

| Parameter | Type             | Optional | Description |
| --------- | ---------------- | -------- | ----------- |
| `opts`    | `map[string]any` | yes      |             |

**Returns:** any

