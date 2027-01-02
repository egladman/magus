---
title: No init function
description: Do the work in a function that someone calls, not in `init`.
tags: [go]
for: any
caught: [gochecknoinits]
origin: the Go proverbs, and the lint settings
---

# No init function

Importing the package reads the environment:

```go
var home string

func init() {
    home = os.Getenv("HOME")
}

func Home() string { return home }
```

```text
gochecknoinits: don't use `init` function
```

## Why

`init` cannot return an error or take an argument, and it runs even for a caller who
needs none of it. A test cannot run it twice.

## Resolution

```go
func Home() (string, error) {
    return os.UserHomeDir()
}
```
