---
title: Every goroutine can stop
description: Give every goroutine a way to stop, and give a constructor that starts one a `Close`.
tags: [go]
for: any
caught: []
origin: the maintainer's review notes
---

# Every goroutine can stop

Nothing ends the loop, so each clock leaks a goroutine:

```go
type Clock struct{ ticks atomic.Int64 }

func NewClock(every time.Duration) *Clock {
    c := &Clock{}
    go func() {
        for range time.Tick(every) {
            c.ticks.Add(1)
        }
    }()
    return c
}

func (c *Clock) Ticks() int64 { return c.ticks.Load() }
```

## Why

A test that makes a hundred clocks leaves a hundred goroutines. One that holds a
file or a connection keeps that too.

## Resolution

Return something that ends it, and wait for it to end:

```go
type Clock struct {
    ticks atomic.Int64
    stop  chan struct{}
    done  chan struct{}
}

func NewClock(every time.Duration) *Clock {
    c := &Clock{stop: make(chan struct{}), done: make(chan struct{})}
    go func() {
        defer close(c.done)
        ticker := time.NewTicker(every)
        defer ticker.Stop()
        for {
            select {
            case <-ticker.C:
                c.ticks.Add(1)
            case <-c.stop:
                return
            }
        }
    }()
    return c
}

func (c *Clock) Ticks() int64 { return c.ticks.Load() }

func (c *Clock) Close() {
    close(c.stop)
    <-c.done
}
```
