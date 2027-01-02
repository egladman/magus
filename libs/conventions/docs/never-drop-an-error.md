---
title: Never drop an error
description: Return an error, handle it, or say in a comment why it cannot matter.
tags: [go]
for: any
caught: [blankerror, errcheck, revive/unhandled-error]
misses: an error that existing code already throws away with `_ =`, and a failed `Close`
origin: the maintainer's review notes
---

# Never drop an error

Both calls can fail, and nobody hears of it:

```go
func Reset(path string) {
    os.Chmod(path, 0o600)
    _ = os.WriteFile(path, []byte("{}"), 0o600)
}
```

```text
blankerror: this drops an error with a blank assignment, and Reset holds more of them than at origin/main: handle it, return it, or say why dropping it is safe in a comment on the same line
errcheck: Error return value of `os.Chmod` is not checked
revive/unhandled-error: Unhandled error in call to function os.Chmod
```

## Why

The failure shows up later as a wrong value somewhere else. By then nothing points
back here.

## Resolution

Return it:

```go
func Reset(path string) error {
    if err := os.Chmod(path, 0o600); err != nil {
        return err
    }
    return os.WriteFile(path, []byte("{}"), 0o600)
}
```
