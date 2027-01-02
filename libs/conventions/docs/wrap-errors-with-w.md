---
title: Wrap errors with %w
description: Put the cause last with `%w`, and compare errors with `errors.Is` and `errors.As`.
tags: [go]
for: any
caught: [errorlint]
origin: the maintainer's review notes
---

# Wrap errors with %w

`%v` turns the cause into text, so the comparison can never be true:

```go
func Read(path string) ([]byte, error) {
    data, err := os.ReadFile(path)
    if err != nil {
        return nil, fmt.Errorf("read settings: %v", err)
    }
    return data, nil
}

func IsMissing(err error) bool { return err == os.ErrNotExist }
```

```text
errorlint: comparing with == will fail on wrapped errors. Use errors.Is to check for a specific error
errorlint: non-wrapping format verb for fmt.Errorf. Use `%w` to format errors
```

## Why

A caller needs the cause to decide what to do. With `%w` it stays inside the new
error, and `errors.Is` looks through the layers.

## Resolution

```go
func Read(path string) ([]byte, error) {
    data, err := os.ReadFile(path)
    if err != nil {
        return nil, fmt.Errorf("read settings: %w", err)
    }
    return data, nil
}

func IsMissing(err error) bool { return errors.Is(err, os.ErrNotExist) }
```
