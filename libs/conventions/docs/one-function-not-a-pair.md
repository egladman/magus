---
title: One function, not a pair
description: Keep one function; do not put a thin wrapper beside a longer variant of it.
tags: [go]
for: any
caught: []
origin: a correction from the maintainer
---

# One function, not a pair

`Age` only fills in one argument of `AgeWhen`:

```go
func Age(born time.Time) int { return AgeWhen(born, time.Now()) }

func AgeWhen(born, now time.Time) int {
    return int(now.Sub(born).Hours() / 24 / 365)
}
```

## Why

A reader has to learn both names and work out which one to call. Each new setting
then needs both changed.

## Resolution

Keep the one that takes what it needs:

```go
func Age(born, now time.Time) int {
    return int(now.Sub(born).Hours() / 24 / 365)
}
```
