---
title: Close the response body
description: Close the body of every HTTP response, also when only the status matters.
tags: [go]
for: any
caught: [bodyclose]
origin: the maintainer's review notes
---

# Close the response body

The body is never closed:

```go
func Status(ctx context.Context, url string) (int, error) {
    req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
    if err != nil {
        return 0, err
    }
    resp, err := http.DefaultClient.Do(req)
    if err != nil {
        return 0, err
    }
    return resp.StatusCode, nil
}
```

```text
bodyclose: response body must be closed
```

## Why

An open body keeps its connection, so the client opens a new one for each request.
A long-running program runs out of them.

## Resolution

```go
func Status(ctx context.Context, url string) (int, error) {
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
