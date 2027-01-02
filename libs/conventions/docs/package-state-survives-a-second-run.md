---
title: Package state survives a second run
description: Before adding package-level state, say what a second run and two runs at once do to it.
tags: [go]
for: any
caught: []
optional: [gochecknoglobals]
origin: a correction from the maintainer, and the local development skill
---

# Package state survives a second run

The first run fills the map, and every later run reads its answers:

```go
var sizes = map[string]int{}

func Size(text string) int {
    if n, ok := sizes[text]; ok {
        return n
    }
    sizes[text] = len(text)
    return sizes[text]
}
```

## Why

A command runs once, and a server runs the same code for hours. There the map never
shrinks, and two goroutines writing to it crash the program.

## Resolution

Let the caller own the state:

```go
type Sizes struct {
    mu    sync.Mutex
    known map[string]int
}

func (s *Sizes) Size(text string) int {
    s.mu.Lock()
    defer s.mu.Unlock()
    if s.known == nil {
        s.known = map[string]int{}
    }
    if _, ok := s.known[text]; !ok {
        s.known[text] = len(text)
    }
    return s.known[text]
}
```
