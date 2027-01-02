---
title: Put the unit in the type
description: Use a type that carries the unit, such as `time.Duration`, not a number whose name ends in the unit.
tags: [go]
for: any
caught: []
origin: the maintainer's review notes
rank: 7
---

# Put the unit in the type

Only the name says that the number is in seconds:

```go
func Wait(timeoutSeconds int) time.Time {
    return time.Now().Add(time.Duration(timeoutSeconds) * time.Second)
}
```

## Why

At the call, `Wait(500)` looks right and waits eight minutes. The compiler catches
a wrong type and never a wrong unit.

## Resolution

Let the type say it:

```go
func Wait(timeout time.Duration) time.Time {
    return time.Now().Add(timeout)
}
```

A struct that mirrors someone else's JSON keeps their number.
