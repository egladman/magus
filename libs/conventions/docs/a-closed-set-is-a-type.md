---
title: A closed set is a type
description: Give a fixed set of values a named type and constants, not bare strings.
tags: [go]
for: any
caught: []
origin: corrections from the maintainer
---

# A closed set is a type

Any string is accepted, and a typing mistake looks like an unknown state:

```go
func IsDone(state string) bool {
    return state == "passed" || state == "failed"
}
```

## Why

A named type lets the compiler refuse a wrong constant. It also gives the set one
place to grow, and `closedswitch` checks every switch over it.

## Resolution

Name the set:

```go
type State string

const (
    Running State = "running"
    Passed  State = "passed"
    Failed  State = "failed"
)

func (s State) IsDone() bool { return s == Passed || s == Failed }
```
