---
title: Pass the context
description: Take `ctx` as the first argument and hand it to every call that can block.
tags: [go]
for: any
caught: [revive/context-as-argument]
misses: a function that blocks and takes no context
optional: [noctx]
origin: the maintainer's review notes
---

# Pass the context

The context comes second, and the request never sees it:

```go
func Fetch(url string, ctx context.Context) (int, error) {
    if err := ctx.Err(); err != nil {
        return 0, err
    }
    req, err := http.NewRequest(http.MethodGet, url, http.NoBody)
    if err != nil {
        return 0, err
    }
    resp, err := http.DefaultClient.Do(req)
    if err != nil {
        return 0, err
    }
    return resp.StatusCode, resp.Body.Close()
}
```

```text
revive/context-as-argument: context.Context should be the first parameter of a function
```

## Why

The caller cancels and the request keeps running. Checking `ctx.Err()` once covers
only the moment before it starts.

## Resolution

Put it first, and pass it on:

```go
func Fetch(ctx context.Context, url string) (int, error) {
    req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
    if err != nil {
        return 0, err
    }
    resp, err := http.DefaultClient.Do(req)
    if err != nil {
        return 0, err
    }
    return resp.StatusCode, resp.Body.Close()
}
```
