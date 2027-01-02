---
title: A comment says why, not what
description: Write a comment only for what the code cannot show, such as the reason or a limit from outside.
tags: [go]
for: any
caught: []
origin: corrections from the maintainer
rank: 10
---

# A comment says why, not what

The comment repeats the line under it:

```go
func Attempts(failures []error) int {
    retries := 1
    for range failures {
        // increment the retry count
        retries++
    }
    return retries
}
```

## Why

A comment that repeats the code costs a line and goes stale. The write guard judges
how long a comment is and how it sounds. It cannot tell whether the reason is worth
saying.

## Resolution

Give the reason, or write nothing:

```go
func Attempts(failures []error) int {
    // The first attempt counts, so the total matches the server's limit.
    retries := 1
    for range failures {
        retries++
    }
    return retries
}
```
