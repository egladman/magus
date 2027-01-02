---
title: Compare the whole value
description: Build the expected value and compare it once; do not check it field by field.
tags: [go]
for: any
caught: [fieldwise]
origin: an analyzer in this repository, and a correction from the maintainer
---

# Compare the whole value

Each field has its own line:

```go
// file: point.go
type Point struct{ X, Y int }

func Flip(p Point) Point { return Point{X: p.Y, Y: p.X} }
// file: point_test.go
func TestFlip(t *testing.T) {
    got := Flip(Point{X: 1, Y: 2})
    assert.Equal(t, 2, got.X)
    assert.Equal(t, 1, got.Y)
}
```

```text
fieldwise: got is asserted one field at a time (X, Y): build the whole expected Point and compare it once, normalizing volatile fields first, so a field added to Point cannot slip past this test
```

## Why

A field added to `Point` tomorrow is checked by nobody, and the test stays green.

## Resolution

```go
// file: point.go
type Point struct{ X, Y int }

func Flip(p Point) Point { return Point{X: p.Y, Y: p.X} }
// file: point_test.go
func TestFlip(t *testing.T) {
    assert.Equal(t, Point{X: 2, Y: 1}, Flip(Point{X: 1, Y: 2}))
}
```
