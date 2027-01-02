---
title: Keep interfaces small
description: Ask for the one or two methods you call, in an interface declared where you use it.
tags: [go]
for: any
caught: [interfacebloat]
misses: four to ten methods, and an interface declared far from where it is used
origin: the maintainer's review notes, and the Go proverbs
---

# Keep interfaces small

The function calls one method and asks for eleven:

```go
type Store interface {
    Get(key string) string
    Put(key, value string)
    Delete(key string)
    Keys() []string
    Len() int
    Clear()
    Lock()
    Unlock()
    Open(path string) error
    Flush() error
    Close() error
}

func Greeting(s Store) string { return fmt.Sprintf("hello %s", s.Get("name")) }
```

```text
interfacebloat: the interface has more than 10 methods: 11
```

## Why

A test of `Greeting` has to supply eleven methods. A reader has to check which of
them it depends on.

## Resolution

Ask for what is called:

```go
type Getter interface {
    Get(key string) string
}

func Greeting(g Getter) string { return fmt.Sprintf("hello %s", g.Get("name")) }
```
