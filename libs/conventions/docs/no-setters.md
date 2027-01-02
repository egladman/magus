---
title: No setters
description: Configure a value when it is built, or return a changed copy; never add a setter.
tags: [go]
for: any
caught: []
origin: corrections from the maintainer
rank: 3
---

# No setters

A setter leaves the value half built until someone calls it:

```go
type Client struct {
    timeout time.Duration
}

func NewClient() *Client { return &Client{timeout: time.Second} }

func (c *Client) SetTimeout(d time.Duration) { c.timeout = d }

func (c *Client) Deadline(now time.Time) time.Time { return now.Add(c.timeout) }
```

## Why

A value that changes after it is built can change while another goroutine reads it.
A reader also has to find every setter call to know what it holds.

## Resolution

Take the setting when the value is built:

```go
type Client struct {
    timeout time.Duration
}

type Option func(*Client)

func WithTimeout(d time.Duration) Option {
    return func(c *Client) { c.timeout = d }
}

func NewClient(opts ...Option) *Client {
    c := &Client{timeout: time.Second}
    for _, opt := range opts {
        opt(c)
    }
    return c
}

func (c *Client) Deadline(now time.Time) time.Time { return now.Add(c.timeout) }
```

A setter that an outside interface asks for stays.
