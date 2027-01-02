---
title: Error text is one lowercase clause
description: Write error text in lowercase plain ASCII, as one clause with no closing period.
tags: [go]
for: any
caught: [revive/error-strings, staticcheck/ST1005, errmsg]
misses: a character outside ASCII, except in the files this repository lists
origin: the maintainer's review notes, and a correction from them
---

# Error text is one lowercase clause

The text is a sentence of its own, with a second one behind a semicolon:

```go
func Open(name string) error {
    if name == "" {
        return errors.New("Name is empty; pass the name of a file.")
    }
    return nil
}
```

```text
errmsg: error-join: a clause joined by "; ": chain context with ": " or use a comma
revive/error-strings: error strings should not be capitalized or end with punctuation or a newline
staticcheck/ST1005: error strings should not be capitalized
staticcheck/ST1005: error strings should not end with punctuation or newlines
```

## Why

Callers put their own words in front of it. The result then reads
`load settings: Name is empty; pass the name of a file.: exit 1`.

## Resolution

```go
func Open(name string) error {
    if name == "" {
        return errors.New("name is empty")
    }
    return nil
}
```
