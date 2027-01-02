---
title: Check the close error of a file you wrote
description: Return the error from closing a file you wrote, because the last bytes can fail there.
tags: [go]
for: any
caught: []
origin: the maintainer's review notes
rank: 8
---

# Check the close error of a file you wrote

The write succeeds, the close fails, and the caller hears that all is well:

```go
func Save(path string, data []byte) error {
    f, err := os.Create(path)
    if err != nil {
        return err
    }
    defer f.Close()
    _, err = f.Write(data)
    return err
}
```

## Why

Some file systems report a full disk only when the file is closed. Our `errcheck`
settings leave `Close` out, because on a file that was only read the error says
nothing.

## Resolution

Join the two errors:

```go
func Save(path string, data []byte) error {
    f, err := os.Create(path)
    if err != nil {
        return err
    }
    _, err = f.Write(data)
    return errors.Join(err, f.Close())
}
```
