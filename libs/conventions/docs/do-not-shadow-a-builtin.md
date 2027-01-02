---
title: Do not shadow a builtin
description: Do not name a variable or argument after a builtin such as `len`, `cap`, `new` or `max`.
tags: [go]
for: any
caught: []
optional: [predeclared, revive/redefines-builtin-id]
origin: the maintainer's review notes
---

# Do not shadow a builtin

Inside this function `max` is a number:

```go
func Clip(text string, max int) string {
    if len(text) <= max {
        return text
    }
    return text[:max]
}
```

## Why

The next person to write `max(a, b)` in this function gets a compile error that
points at their line, not at the argument.

## Resolution

Say what it limits:

```go
func Clip(text string, limit int) string {
    if len(text) <= limit {
        return text
    }
    return text[:limit]
}
```
