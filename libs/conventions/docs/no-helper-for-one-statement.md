---
title: No helper for one plain statement
description: Write the plain statement where it is used; do not hide it in a helper.
tags: [go]
for: any
caught: [passthrough]
misses: a helper the change does not touch, an exported one, and one whose body is more than a single call
origin: corrections from the maintainer
rank: 9
---

# No helper for one plain statement

The helper's name says less than the line it replaces:

```go
func Names(lines []string) []string {
    names := make([]string, 0, len(lines))
    for _, line := range lines {
        names = append(names, cleaned(line))
    }
    return names
}

func cleaned(line string) string {
    return strings.TrimSpace(line)
}
```

```text
passthrough: cleaned returns one call and has one use site: inline it; Inline this helper. Only a person adds an exit, with its reason, in the project's analyzers.yaml
```

## Why

Each helper is one more jump and one more name to trust. `setIf(&c.Name, name)` is
worse than the `if` it hides, and no check reports that one.

## Resolution

Write the statement:

```go
func Names(lines []string) []string {
    names := make([]string, 0, len(lines))
    for _, line := range lines {
        names = append(names, strings.TrimSpace(line))
    }
    return names
}
```
