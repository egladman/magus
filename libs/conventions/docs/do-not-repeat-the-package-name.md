---
title: Do not repeat the package name
description: Leave the package's name out of the names it exports.
tags: [go]
for: any
caught: [stutter]
origin: corrections from the maintainer
---

# Do not repeat the package name

A caller writes `example.ExampleStore`:

```go
type ExampleStore struct{ Path string }
```

```text
stutter: example.ExampleStore stutters: it reads as example.example... at every call site; drop the package name from the symbol, or add "example" to stutter's allow setting and say why
```

## Why

Every use carries the package name already. The second copy makes each line longer
and adds nothing.

## Resolution

A caller now writes `example.Store`:

```go
type Store struct{ Path string }
```
