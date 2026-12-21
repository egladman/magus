---
title: hex module
generated_from: reference/buzz/
aliases: [modules/hex]
description: Hex text codec.
tags: [hex, module, stdlib, magusfile]
---

# hex

Hex text codec.

> **Naming convention:** import the module under its full path (`import "encoding/hex"`), reach members with a backslash, and call methods in `camelCase`: `hex\someMethod`.

## Methods

### encode

Encode data as lowercase hex.

**Signature:** `hex\encode(data) -> string` - [source](https://github.com/egladman/magus/blob/main/std/encoding/hex/hex.go)

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `data`    | `string` |          |             |

**Returns:** string

### decode

Decode a hex string; errors on malformed input.

**Signature:** `hex\decode(s) -> string` - [source](https://github.com/egladman/magus/blob/main/std/encoding/hex/hex.go)

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `s`       | `string` |          |             |

**Returns:** string

