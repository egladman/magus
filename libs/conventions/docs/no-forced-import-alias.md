---
title: No forced import alias
description: Treat an import that needs an alias as a sign that a package has the wrong name or place.
tags: [go]
for: any
caught: [revive/redundant-import-alias]
misses: an alias the code needs because two packages share a name
origin: corrections from the maintainer
---

# No forced import alias

The alias repeats the name that the package already has:

```go
import strings "strings"

func Shout(text string) string { return strings.ToUpper(text) }
```

```text
revive/redundant-import-alias: Import alias "strings" is redundant
```

## Why

An alias gives one package two names, and a search for either misses half of its
uses. When two packages force one, the better fix is to rename a package.

## Resolution

```go
import "strings"

func Shout(text string) string { return strings.ToUpper(text) }
```
