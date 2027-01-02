---
title: No factory, manager or helper
description: Name a type for what it holds or does; never Factory, Impl, Helper, Manager or Util.
tags: [go]
for: any
caught: []
origin: the maintainer's review notes
---

# No factory, manager or helper

`Manager` fits any type at all:

```go
type SessionManager struct {
    open map[string]bool
}

func (m SessionManager) IsOpen(id string) bool { return m.open[id] }

func NewSessionManager(ids []string) SessionManager {
    m := SessionManager{open: map[string]bool{}}
    for _, id := range ids {
        m.open[id] = true
    }
    return m
}
```

## Why

A name that fits everything keeps nothing out, so the type collects whatever has no
other home.

## Resolution

Say what it holds:

```go
type OpenSessions map[string]bool

func NewOpenSessions(ids []string) OpenSessions {
    open := OpenSessions{}
    for _, id := range ids {
        open[id] = true
    }
    return open
}

func (s OpenSessions) Has(id string) bool { return s[id] }
```
