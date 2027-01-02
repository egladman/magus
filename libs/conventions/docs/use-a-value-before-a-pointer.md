---
title: Use a value before a pointer
description: Pass and return a value unless absence, identity, mutation or a profile calls for a pointer.
tags: [go]
for: any
caught: []
origin: the maintainer's review notes
---

# Use a value before a pointer

Nothing changes the point, and nothing needs to know which one it is:

```go
type Point struct{ X, Y int }

func Middle(a, b *Point) *Point {
    return &Point{X: (a.X + b.X) / 2, Y: (a.Y + b.Y) / 2}
}
```

## Why

A pointer raises two questions: can it be nil, and does someone else change it? A
value answers both.

## Resolution

Pass the value:

```go
type Point struct{ X, Y int }

func Middle(a, b Point) Point {
    return Point{X: (a.X + b.X) / 2, Y: (a.Y + b.Y) / 2}
}
```
