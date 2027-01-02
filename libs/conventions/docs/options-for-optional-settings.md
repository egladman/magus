---
title: Options for optional settings
description: Take optional settings as `With...` functions, and keep the struct they fill private.
tags: [go]
for: taste
caught: []
origin: the maintainer's review notes, and the Go proverbs
---

# Options for optional settings

The caller fills a public struct, and a zero could mean unset or zero:

```go
type Config struct {
    Retries int
}

type Client struct{ retries int }

func NewClient(c Config) Client { return Client{retries: c.Retries} }

func (c Client) Attempts() int { return c.retries + 1 }
```

## Why

An option says which setting was given. A new one breaks no caller, and the default
stays in one place.

## Resolution

Offer one function per setting:

```go
type Client struct{ retries int }

type Option func(*Client)

func WithRetries(n int) Option {
    return func(c *Client) { c.retries = n }
}

func NewClient(opts ...Option) Client {
    c := Client{retries: 3}
    for _, opt := range opts {
        opt(&c)
    }
    return c
}

func (c Client) Attempts() int { return c.retries + 1 }
```

The analyzers in this folder take a public `Options` struct, because their settings
are read from YAML.
