---
title: Standard library before lo
description: Use `slices` and `maps` before `samber/lo` when both can do it.
tags: [go]
for: any
caught: []
origin: the maintainer's review notes
---

# Standard library before lo

The standard library has the same function:

```go
func IsWeekend(day string) bool {
    return lo.Contains([]string{"saturday", "sunday"}, day)
}
```

## Why

Every Go reader knows `slices.Contains`. A dependency that does the same adds a name
to learn and a version to keep.

## Resolution

```go
func IsWeekend(day string) bool {
    return slices.Contains([]string{"saturday", "sunday"}, day)
}
```

Keep `lo` for what the standard library lacks, such as `lo.Map` and `lo.GroupBy`.
