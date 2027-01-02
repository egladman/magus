---
title: No bool argument
description: Split a function that a `bool` steers, or name the choice with an option.
tags: [go]
for: any
caught: []
optional: [revive/flag-parameter]
origin: the maintainer's review notes
---

# No bool argument

A call reads `Title(name, true)`, and nothing says what is true:

```go
func Title(name string, loud bool) string {
    if loud {
        return strings.ToUpper(name)
    }
    return name
}
```

## Why

The reader has to open the function to learn what the argument means. The function
also does two jobs, one on each side of the `if`.

## Resolution

Give each job a name:

```go
func Title(name string) string { return strings.TrimSpace(name) }

func LoudTitle(name string) string { return strings.ToUpper(Title(name)) }
```

A `bool` that is stored and not branched on, such as `SetEnabled(true)`, reads well.
