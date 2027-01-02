---
title: Return early
description: Deal with the failure and return, so the normal path stays at the left edge.
tags: [go]
for: any
caught: [revive/early-return]
misses: a normal path that returns inside `if err == nil`, and an `else` after a block that returns
origin: the linter settings
---

# Return early

The normal path is indented, and the failure is far from its test:

```go
func Double(text string) (int, error) {
    var size int
    if text != "" {
        size = len(text)
    } else {
        return 0, errors.New("text is empty")
    }
    return size * 2, nil
}
```

```text
revive/early-return: if c { ... } else { ... return } can be simplified to if !c { ... return } ...
```

## Why

The reader holds every open condition in mind until its `else`. A flat function lets
each one go.

## Resolution

Turn the test around:

```go
func Double(text string) (int, error) {
    if text == "" {
        return 0, errors.New("text is empty")
    }
    return len(text) * 2, nil
}
```
