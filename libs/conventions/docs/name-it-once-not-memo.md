---
title: Name a compute-once type for what it does
description: Name a type that computes its value one time `Once`, never `Memo`.
tags: [go]
for: taste
caught: []
origin: a correction from the maintainer
---

# Name a compute-once type for what it does

`Memo` is short for a word that most readers have to look up:

```go
type PathMemo struct {
    once sync.Once
    path string
}

func (m *PathMemo) Path() string {
    m.once.Do(func() { m.path = filepath.Join("a", "b") })
    return m.path
}
```

## Why

The standard library calls this `sync.Once` and `sync.OnceValue`. The same word means
the same thing here.

## Resolution

Use the word Go uses. `benchbeside` then asks for the benchmark:

```go
// file: path.go
type PathOnce struct {
    once sync.Once
    path string
}

func (o *PathOnce) Path() string {
    o.once.Do(func() { o.path = filepath.Join("a", "b") })
    return o.path
}
// file: path_test.go
func BenchmarkPathOnce(b *testing.B) {
    var path PathOnce
    for b.Loop() {
        path.Path()
    }
}
```
