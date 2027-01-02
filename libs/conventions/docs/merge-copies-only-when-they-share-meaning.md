---
title: Merge copies only when they share meaning
description: Merge similar code only when the copies mean the same thing, take the same settings and share their bugs, and a third caller exists.
tags: [go]
for: any
caught: []
origin: corrections from the maintainer, and the design page on copies
---

# Merge copies only when they share meaning

Two limits that happen to look alike now share a function and a switch:

```go
type Kind string

func Limit(k Kind, size int) int {
    if k == "upload" {
        return min(size, 100)
    }
    return min(size, 20)
}

func UploadLimit(size int) int { return Limit("upload", size) }

func PageLimit(size int) int { return Limit("page", size) }
```

## Why

The upload limit and the page limit change for different reasons. Once merged, each
change to one has to be checked against the other. Two or three similar lines cost
less than that.

## Resolution

Keep both, each saying its own limit:

```go
func UploadLimit(size int) int { return min(size, 100) }

func PageLimit(size int) int { return min(size, 20) }
```
