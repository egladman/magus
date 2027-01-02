---
title: One receiver kind per type
description: Give every method of a type a pointer receiver, or every one a value receiver.
tags: [go]
for: any
caught: []
optional: [recvcheck]
origin: the maintainer's review notes
---

# One receiver kind per type

One method takes a copy and the other does not:

```go
type Counter struct{ n int }

func (c *Counter) Add() { c.n++ }

func (c Counter) Value() int { return c.n }
```

## Why

Only `*Counter` has both methods, so a `Counter` held as a value does not satisfy an
interface that wants them. A copy of a type holding a mutex is also a bug.

## Resolution

Use the pointer for all of them once one needs it:

```go
type Counter struct{ n int }

func (c *Counter) Add() { c.n++ }

func (c *Counter) Value() int { return c.n }
```
