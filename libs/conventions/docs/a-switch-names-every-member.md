---
title: A switch names every member
description: In a switch over a closed set, write a case for every member and no `default`.
tags: [go]
for: any
caught: [closedswitch]
optional: [exhaustive]
origin: the maintainer's ruling on switches
---

# A switch names every member

`Stopped` falls into the default, and so does any state added later:

```go
type State int

const (
    Waiting State = iota
    Running
    Stopped
)

func (s State) Label() string {
    switch s {
    case Waiting:
        return "waiting"
    case Running:
        return "running"
    default:
        return "unknown"
    }
}
```

```text
closedswitch: switch over State misses Stopped and keeps a default arm: add `case Stopped:` and delete the default arm; Label holds 1 such switches and the exhaustive-switch baseline records 0: fix this one, since the baseline only shrinks
```

## Why

A new member compiles without complaint and gets the wrong answer. Without a
`default`, the check lists every switch that has to change.

## Resolution

Name them all, and answer for a stray value after the switch:

```go
type State int

const (
    Waiting State = iota
    Running
    Stopped
)

func (s State) Label() string {
    switch s {
    case Waiting:
        return "waiting"
    case Running:
        return "running"
    case Stopped:
        return "stopped"
    }
    return fmt.Sprintf("state %d", int(s))
}
```

A switch over an open set, such as text from a user, still needs its `default`.
