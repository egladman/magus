---
title: Format instead of joining
description: Build text from several values with `fmt.Sprintf`, not with a chain of `+`.
tags: [go]
for: taste
caught: [stringjoin]
origin: an analyzer in this repository
---

# Format instead of joining

The quotes hide where the spaces are:

```go
func Line(name, place string) string {
    return "hello " + name + " from " + place
}
```

```text
stringjoin: string built from 4 operands joined with +: format it with fmt.Sprintf
```

## Why

With a format, the shape of the text is in one piece. It is easier to check and to
change.

## Resolution

```go
func Line(name, place string) string {
    return fmt.Sprintf("hello %s from %s", name, place)
}
```
