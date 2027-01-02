---
title: Return an error, never panic
description: Return an error for anything a caller could send; never panic on it.
tags: [go]
for: any
caught: []
origin: corrections from the maintainer, and the Go proverbs
rank: 4
---

# Return an error, never panic

A negative size is a caller's mistake, and it ends the whole program:

```go
func Allocate(size int) []byte {
    if size < 0 {
        panic("negative size")
    }
    return make([]byte, size)
}
```

## Why

A panic takes the choice away from the caller. In a server it can end every other
request too.

## Resolution

Say what was wrong and let the caller decide:

```go
func Allocate(size int) ([]byte, error) {
    if size < 0 {
        return nil, fmt.Errorf("size %d is negative", size)
    }
    return make([]byte, size), nil
}
```
