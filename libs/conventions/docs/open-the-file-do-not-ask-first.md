---
title: Open the file, do not ask first
description: Do the thing and handle its failure; do not check and then act.
tags: [go]
for: any
caught: []
origin: the maintainer's review notes
---

# Open the file, do not ask first

The file can go away between the check and the read:

```go
func Read(path string) ([]byte, error) {
    if _, err := os.Stat(path); err != nil {
        return []byte{}, err
    }
    return os.ReadFile(path)
}
```

## Why

Another process can act between the two calls. The second call reports the same
failure anyway, so the first adds nothing.

## Resolution

Open it and read the error:

```go
func Read(path string) ([]byte, error) {
    data, err := os.ReadFile(path)
    if errors.Is(err, os.ErrNotExist) {
        return []byte{}, nil
    }
    return data, err
}
```

To create a file only once, open it with `os.O_CREATE|os.O_EXCL`.
