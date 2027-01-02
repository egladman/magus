---
title: Check the error on the next line
description: Check an error, or a nil, on the line after the value is made.
tags: [go]
for: any
caught: []
optional: [wsl_v5]
origin: a correction from the maintainer
rank: 1
---

# Check the error on the next line

The name is worked out before the code asks whether the read failed:

```go
func Load(path string) (string, error) {
    data, err := os.ReadFile(path)
    name := filepath.Base(path)
    if err != nil {
        return "", err
    }

    return fmt.Sprintf("%s: %s", name, data), nil
}
```

## Why

A reader sees the call and its failure as one step. A line in between makes them
check whether it runs when the call failed, and whether it reads a value that is
not there.

## Resolution

Check first, then go on:

```go
func Load(path string) (string, error) {
    data, err := os.ReadFile(path)
    if err != nil {
        return "", err
    }

    name := filepath.Base(path)

    return fmt.Sprintf("%s: %s", name, data), nil
}
```

Two things may stand in between: cleanup such as `cancel()`, and a value the
condition itself uses.
