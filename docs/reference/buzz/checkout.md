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

### recordBinary

Vouch that the bytes hashing to binary, sha256:<hex>, were built from inputs, the sha256:<hex> digest the workspace's checkout.inputs script prints. Returns the entry that stands afterwards: an earlier one whose file still holds its bytes wins, and the caller places those. Not built yet: every call fails.

**Signature:** `checkout\recordBinary(inputs, binary) -> result\Result::<Entry>` - [source](https://github.com/egladman/magus/blob/main/std/checkout.go)

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `inputs`  | `string` |          |             |
| `binary`  | `string` |          |             |

**Returns:** map[string]any

### findBinary

The vouched binary recorded for inputs, from the user's index: its hash and the path its bytes were put at. null when none is recorded; an index that cannot be read fails.

**Signature:** `checkout\findBinary(inputs) -> result\Result::<Entry?>` - [source](https://github.com/egladman/magus/blob/main/std/checkout.go)

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `inputs`  | `string` |          |             |

**Returns:** map[string]any

