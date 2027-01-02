---
title: Name an interface for what it does
description: Name an interface for the action it offers, often with an -er ending, and not by forcing one.
tags: [go]
for: any
caught: []
origin: corrections from the maintainer
---

# Name an interface for what it does

The name says that it is an interface, and nothing about what it offers:

```go
type IDocument interface {
    Render() ([]byte, error)
}

func Size(d IDocument) (int, error) {
    data, err := d.Render()
    return len(data), err
}
```

## Why

A caller reads the name to learn what to pass. An ending that is not a word, such as
`Versioner`, helps no more than `IDocument` does.

## Resolution

Name the action:

```go
type Renderer interface {
    Render() ([]byte, error)
}

func Size(r Renderer) (int, error) {
    data, err := r.Render()
    return len(data), err
}
```
