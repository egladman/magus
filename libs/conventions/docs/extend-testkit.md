---
title: Extend testkit
description: Add what a test needs to `libs/testkit`; do not build a pretend run inside the test.
tags: [go]
for: repository
caught: []
origin: a correction from the maintainer
---

# Extend testkit

The test builds its own stand-in for a run:

```go
// file: report.go
type Result struct {
    Target string
    Passed bool
}

func Line(r Result) string {
    if r.Passed {
        return fmt.Sprintf("[pass] %s", r.Target)
    }
    return fmt.Sprintf("[fail] %s", r.Target)
}
// file: report_test.go
func TestAPassingTarget(t *testing.T) {
    pretend := func(target string) Result { return Result{Target: target, Passed: true} }
    assert.Equal(t, "[pass] build", Line(pretend("build")))
}
```

## Why

A stand-in agrees with the test that wrote it. It goes on passing when a real run
starts to return something else.

## Resolution

Put one real run where every test can use it. `Workspace` stands for testkit here:

```go
// file: report.go
type Result struct {
    Target string
    Passed bool
}

type Workspace struct{ Targets map[string]func() error }

func (w Workspace) Run(target string) Result {
    run, ok := w.Targets[target]
    return Result{Target: target, Passed: ok && run() == nil}
}

func Line(r Result) string {
    if r.Passed {
        return fmt.Sprintf("[pass] %s", r.Target)
    }
    return fmt.Sprintf("[fail] %s", r.Target)
}
// file: report_test.go
func TestAPassingTarget(t *testing.T) {
    w := Workspace{Targets: map[string]func() error{"build": func() error { return nil }}}
    assert.Equal(t, "[pass] build", Line(w.Run("build")))
}
```
