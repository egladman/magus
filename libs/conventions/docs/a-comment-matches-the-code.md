---
title: A comment matches the code
description: Change the comment when you change what the code does, and trust the code when they differ.
tags: [go]
for: any
caught: []
origin: the maintainer's review notes
---

# A comment matches the code

The comment promises an error that the code never returns:

```go
// Port returns the port in text, or an error when it is out of range.
func Port(text string) (int, error) {
    return strconv.Atoi(text)
}
```

## Why

A caller who believes the comment leaves out their own check. A wrong comment is
worse than none.

## Resolution

Make them agree, here by doing what was promised:

```go
// Port returns the port in text, or an error when it is out of range.
func Port(text string) (int, error) {
    port, err := strconv.Atoi(text)
    if err != nil {
        return 0, err
    }
    if port < 1 || port > 65535 {
        return 0, fmt.Errorf("port %d is out of range", port)
    }
    return port, nil
}
```
