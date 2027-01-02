---
title: Delete unused exports
description: Delete exported code that nobody calls, and do not export what one package uses.
tags: [go]
for: any
caught: [unused]
misses: every exported name; `magus refs` answers for one name at a time
origin: the maintainer's review notes, and the design page on deleting
---

# Delete unused exports

Neither function has a caller, and only one is reported:

```go
func Hours(minutes int) int { return minutes / 60 }

func days(minutes int) int { return minutes / 60 / 24 }
```

```text
unused: func days is unused
```

## Why

An exported name looks like a promise. Each later change has to keep it working for
callers that do not exist.

## Resolution

Keep what is called, and export only what leaves the package:

```go
func Report(minutes int) string { return fmt.Sprintf("%d h", hours(minutes)+1) }

func hours(minutes int) int {
    whole := minutes / 60
    return max(whole, 0)
}
```
