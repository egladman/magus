---
title: Put behavior on the type that owns the data
description: Write a method on the type that owns the data before writing a loose helper.
tags: [go]
for: any
caught: []
origin: corrections from the maintainer
rank: 6
---

# Put behavior on the type that owns the data

The function needs nothing but the value it is handed:

```go
type Diff struct {
    Paths []string
}

func DiffTouches(d Diff, path string) bool {
    return slices.Contains(d.Paths, path)
}
```

## Why

Nobody reading `Diff` finds the function, so the next person writes it again. A
method shows up beside the type in its documentation and in the editor.

## Resolution

Make it a method:

```go
type Diff struct {
    Paths []string
}

func (d Diff) Touches(path string) bool {
    return slices.Contains(d.Paths, path)
}
```
