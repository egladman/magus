---
title: layout module
generated_from: reference/buzz/
aliases: [modules/layout]
description: Bindings for the Go package github.com/egladman/magus/libs/termkit/layout, generated from its exported API.
tags: [layout, module, stdlib, magusfile]
---

# layout

Bindings for the Go package github.com/egladman/magus/libs/termkit/layout, generated from its exported API. A value with state is an int handle. Record methods belong to typed objects. Writers are standard error and readers standard input.

> **Naming convention:** import the module under its full path (`import "termkit/layout"`), reach members with a backslash, and call methods in `camelCase`: `layout\someMethod`.

## Methods

### diff

Diff builds both trees with [PathNodes] and marks what changed.

**Signature:** `layout\diff(before, after) -> TreeDiff` - [source](https://github.com/egladman/magus/blob/main/std/termkit/gen/layout/module.go)

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `before`  | `any` |          |             |
| `after`   | `any` |          |             |

**Returns:** map[string]any

### cols

Cols is the display width of s in terminal columns.

**Signature:** `layout\cols(s) -> int` - [source](https://github.com/egladman/magus/blob/main/std/termkit/gen/layout/module.go)

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `s`       | `string` |          |             |

**Returns:** int

### fit

Fit shortens text to width columns, ending in "..." when it cut.

**Signature:** `layout\fit(text, width) -> string` - [source](https://github.com/egladman/magus/blob/main/std/termkit/gen/layout/module.go)

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `text`    | `string` |          |             |
| `width`   | `int`    |          |             |

**Returns:** string

### clip

Clip shortens s to cols columns without an ellipsis, never cutting inside an escape sequence and closing any style the cut left open.

**Signature:** `layout\clip(s, cols) -> string` - [source](https://github.com/egladman/magus/blob/main/std/termkit/gen/layout/module.go)

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `s`       | `string` |          |             |
| `cols`    | `int`    |          |             |

**Returns:** string

### clipBytes

ClipBytes shortens plain text to nBytes bytes, ellipsis included, never splitting a rune.

**Signature:** `layout\clipBytes(s, nBytes) -> string` - [source](https://github.com/egladman/magus/blob/main/std/termkit/gen/layout/module.go)

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `s`       | `string` |          |             |
| `nBytes`  | `int`    |          |             |

**Returns:** string

### columns

Columns starts the metadata of every row one column after the longest label, capped at [MaxLabel].

**Signature:** `layout\columns(rows, width, meta, selected) -> any` - [source](https://github.com/egladman/magus/blob/main/std/termkit/gen/layout/module.go)

| Parameter  | Type     | Optional | Description |
| ---------- | -------- | -------- | ----------- |
| `rows`     | `any`    |          |             |
| `width`    | `int`    |          |             |
| `meta`     | `string` |          |             |
| `selected` | `string` |          |             |

**Returns:** any

### tree

Tree draws branches, one line each, in the order given.

**Signature:** `layout\tree(branches, ascii, guide) -> any` - [source](https://github.com/egladman/magus/blob/main/std/termkit/gen/layout/module.go)

| Parameter  | Type     | Optional | Description |
| ---------- | -------- | -------- | ----------- |
| `branches` | `any`    |          |             |
| `ascii`    | `bool`   |          |             |
| `guide`    | `string` |          |             |

**Returns:** any

### pathNodes

PathNodes builds the branches of a tree of slash-separated paths, children sorted by name.

**Signature:** `layout\pathNodes(paths) -> any` - [source](https://github.com/egladman/magus/blob/main/std/termkit/gen/layout/module.go)

| Parameter | Type       | Optional | Description |
| --------- | ---------- | -------- | ----------- |
| `paths`   | `[]string` |          |             |

**Returns:** any

### hints

Hints joins hints into one row no wider than width columns.

**Signature:** `layout\hints(hints, width, style) -> Line` - [source](https://github.com/egladman/magus/blob/main/std/termkit/gen/layout/module.go)

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `hints`   | `any`    |          |             |
| `width`   | `int`    |          |             |
| `style`   | `string` |          |             |

**Returns:** map[string]any

### maxLabel

MaxLabel caps the column [Columns] aligns metadata to.

**Signature:** `layout\maxLabel() -> int` - [source](https://github.com/egladman/magus/blob/main/std/termkit/gen/layout/module.go)

**Returns:** int

### separator

Separator joins metadata items and hints.

**Signature:** `layout\separator() -> string` - [source](https://github.com/egladman/magus/blob/main/std/termkit/gen/layout/module.go)

**Returns:** string

### changeNone

The value of ChangeNone.

**Signature:** `layout\changeNone() -> string` - [source](https://github.com/egladman/magus/blob/main/std/termkit/gen/layout/module.go)

**Returns:** string

### changeAdded

The value of ChangeAdded.

**Signature:** `layout\changeAdded() -> string` - [source](https://github.com/egladman/magus/blob/main/std/termkit/gen/layout/module.go)

**Returns:** string

### changeRemoved

The value of ChangeRemoved.

**Signature:** `layout\changeRemoved() -> string` - [source](https://github.com/egladman/magus/blob/main/std/termkit/gen/layout/module.go)

**Returns:** string

### changeMoved

The value of ChangeMoved.

**Signature:** `layout\changeMoved() -> string` - [source](https://github.com/egladman/magus/blob/main/std/termkit/gen/layout/module.go)

**Returns:** string

### tagNone

The value of TagNone.

**Signature:** `layout\tagNone() -> string` - [source](https://github.com/egladman/magus/blob/main/std/termkit/gen/layout/module.go)

**Returns:** string

### tagCycle

The value of TagCycle.

**Signature:** `layout\tagCycle() -> string` - [source](https://github.com/egladman/magus/blob/main/std/termkit/gen/layout/module.go)

**Returns:** string

### tagRepeat

The value of TagRepeat.

**Signature:** `layout\tagRepeat() -> string` - [source](https://github.com/egladman/magus/blob/main/std/termkit/gen/layout/module.go)

**Returns:** string

### asciiGuides

ASCIIGuides is the fallback glyph set for a terminal that is not UTF-8.

**Signature:** `layout\asciiGuides() -> Guides` - [source](https://github.com/egladman/magus/blob/main/std/termkit/gen/layout/module.go)

**Returns:** map[string]any

### unicodeGuides

UnicodeGuides is the glyph set [Tree] draws on a UTF-8 terminal.

**Signature:** `layout\unicodeGuides() -> Guides` - [source](https://github.com/egladman/magus/blob/main/std/termkit/gen/layout/module.go)

**Returns:** map[string]any

