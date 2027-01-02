---
title: Show a hidden limit in the type
description: Put a limit the code relies on into a name, a type or a constructor, not into a comment.
tags: [go]
for: any
caught: []
origin: the maintainer's review notes
---

# Show a hidden limit in the type

Only the comment says that the names must be sorted:

```go
// Has reports whether name is in names, which must be sorted.
func Has(names []string, name string) bool {
    _, found := slices.BinarySearch(names, name)
    return found
}
```

## Why

A caller who misses the comment gets a wrong answer and no error. A reviewer has to
check every call.

## Resolution

Make a type that cannot be built unsorted:

```go
type SortedNames struct{ names []string }

func NewSortedNames(names []string) SortedNames {
    return SortedNames{names: slices.Sorted(slices.Values(names))}
}

func (s SortedNames) Has(name string) bool {
    _, found := slices.BinarySearch(s.names, name)
    return found
}
```
