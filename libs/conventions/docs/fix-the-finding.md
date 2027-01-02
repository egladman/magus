---
title: Fix the finding
description: Change the code a linter reports; do not add a comment that silences it.
tags: [go]
for: repository
caught: []
origin: a correction from the maintainer, and the lint settings
---

# Fix the finding

The comment hides the finding and gives no reason:

```go
func Find(names map[string]*int, name string) (*int, error) {
    if n, ok := names[name]; ok {
        return n, nil
    }
    return nil, nil //nolint:nilnil
}
```

## Why

The caller still gets nothing and no error. The comment also hides the next finding
on that line. `nolintlint` is on here and accepts a comment that gives no reason.

## Resolution

Return what the linter asks for:

```go
var ErrMissing = errors.New("no such name")

func Find(names map[string]*int, name string) (*int, error) {
    if n, ok := names[name]; ok {
        return n, nil
    }
    return nil, ErrMissing
}
```

The comments that exist today are cleaned up over time. Add no new one.
