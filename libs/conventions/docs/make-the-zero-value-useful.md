---
title: Make the zero value useful
description: Design a type so that its zero value works without a constructor.
tags: [go]
for: any
caught: []
origin: a correction from the maintainer, and the Go proverbs
---

# Make the zero value useful

A `Tally` declared with `var` panics on its first `Add`:

```go
type Tally struct {
    counts map[string]int
}

func NewTally() *Tally { return &Tally{counts: map[string]int{}} }

func (t *Tally) Add(name string) { t.counts[name]++ }

func (t *Tally) Count(name string) int { return t.counts[name] }
```

## Why

A type that works at zero can be a plain field of another type. Nobody has to
remember a constructor.

## Resolution

Make the map when it is first needed:

```go
type Tally struct {
    counts map[string]int
}

func (t *Tally) Add(name string) {
    if t.counts == nil {
        t.counts = map[string]int{}
    }
    t.counts[name]++
}

func (t *Tally) Count(name string) int { return t.counts[name] }
```
