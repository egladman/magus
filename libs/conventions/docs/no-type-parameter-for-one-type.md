---
title: No type parameter for one type
description: Write the concrete type until a function is called with a second one.
tags: [go]
for: any
caught: []
origin: the maintainer's review notes
---

# No type parameter for one type

Every caller passes strings:

```go
func First[T any](items []T, fallback T) T {
    if len(items) == 0 {
        return fallback
    }
    return items[0]
}

func Title(names []string) string { return First(names, "untitled") }
```

## Why

A type parameter tells the reader that several types matter here. When only one
does, they look for the others.

## Resolution

Name the type:

```go
func FirstName(names []string, fallback string) string {
    if len(names) == 0 {
        return fallback
    }
    return names[0]
}

func Title(names []string) string { return FirstName(names, "untitled") }
```
