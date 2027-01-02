---
title: A constructor says what it builds
description: Name the thing a constructor returns when a bare `New` would leave it open.
tags: [go]
for: any
caught: []
origin: the maintainer's review notes, and a correction from them
---

# A constructor says what it builds

The package holds two types, and `New` builds one of them:

```go
type Reader struct{ Path string }

type Writer struct{ Path string }

func New(path string) Reader { return Reader{Path: path} }

func NewWriter(path string) Writer { return Writer{Path: path} }
```

## Why

`store.New(path)` at a call says nothing about what comes back. The reader has to
open the package.

## Resolution

Name both:

```go
type Reader struct{ Path string }

type Writer struct{ Path string }

func NewReader(path string) Reader { return Reader{Path: path} }

func NewWriter(path string) Writer { return Writer{Path: path} }
```

A package that builds one thing, such as `list.New`, keeps the short name.
