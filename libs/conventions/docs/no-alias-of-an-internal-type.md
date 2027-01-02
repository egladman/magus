---
title: No alias of an internal type
description: Do not export an alias of a type from an `internal` package; declare the type where it is public.
tags: [go]
for: any
caught: [internalalias]
origin: a correction from the maintainer
---

# No alias of an internal type

The alias hands out a type that callers cannot look up:

```go
// file: store.go
package example

import "github.com/egladman/magus/example/no-alias-of-an-internal-type/wrong/internal/disk"

type Store = disk.Store
// file: internal/disk/disk.go
package disk

type Store struct{ Path string }
```

```text
internalalias: Store aliases github.com/egladman/magus/example/no-alias-of-an-internal-type/wrong/internal/disk.Store; define the contract in its public package and let the implementation use it
```

## Why

Every change to the internal type is now a change to the public one. Nothing in
`internal` says so.

## Resolution

Declare it where it is used:

```go
type Store struct{ Path string }
```
