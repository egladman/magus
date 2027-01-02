---
title: Avoid a slice of pointers
description: Prefer a slice of values to a slice of pointers, and a named type to a slice of slices.
tags: [go]
for: taste
caught: []
origin: corrections from the maintainer
---

# Avoid a slice of pointers

Every element can be nil, and every element can be shared:

```go
type Job struct{ Name string }

func Names(jobs []*Job) []string {
    names := make([]string, 0, len(jobs))
    for _, job := range jobs {
        names = append(names, job.Name)
    }
    return names
}
```

## Why

The loop panics on a nil element, so each reader has to ask whether one can be
there. The values also sit apart in memory.

## Resolution

Hold the values:

```go
type Job struct{ Name string }

func Names(jobs []Job) []string {
    names := make([]string, 0, len(jobs))
    for _, job := range jobs {
        names = append(names, job.Name)
    }
    return names
}
```

Keep the pointers when the elements are shared on purpose.
