---
title: errgroup for real fan-out
description: Use `errgroup` when work really runs at once, `errors.Join` when every failure matters, and a plain check otherwise.
tags: [go]
for: any
caught: []
origin: the maintainer's review notes
---

# errgroup for real fan-out

Two steps that take no time run in goroutines:

```go
func Validate(name, path string) error {
    var g errgroup.Group
    g.Go(func() error {
        if name == "" {
            return errors.New("name is empty")
        }
        return nil
    })
    g.Go(func() error {
        if path == "" {
            return errors.New("path is empty")
        }
        return nil
    })
    return g.Wait()
}
```

## Why

The group reports only the first failure, so the caller fixes one and meets the
other. Goroutines also cost more here than the work they carry.

## Resolution

Join the failures the caller should see together:

```go
func Validate(name, path string) error {
    var problems []error
    if name == "" {
        problems = append(problems, errors.New("name is empty"))
    }
    if path == "" {
        problems = append(problems, errors.New("path is empty"))
    }
    return errors.Join(problems...)
}
```
