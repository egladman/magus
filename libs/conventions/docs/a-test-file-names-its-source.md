---
title: A test file names its source
description: Put the tests of `foo.go` in `foo_test.go`, and start no second test file for it.
tags: [go]
for: any
caught: [testpair]
origin: corrections from the maintainer
---

# A test file names its source

The test of `double.go` sits in a file named for one case:

```go
// file: double.go
func Double(n int) int { return n * 2 }
// file: double_negative_test.go
func TestANegativeStaysNegative(t *testing.T) {
    assert.Equal(t, -4, Double(-2))
}
```

```text
testpair: double_negative_test.go narrows double.go; these tests belong in double_test.go
```

## Why

Someone who changes `double.go` opens `double_test.go` and takes what they see for
all of it. They then write the same test again.

## Resolution

```go
// file: double.go
func Double(n int) int { return n * 2 }
// file: double_test.go
func TestANegativeStaysNegative(t *testing.T) {
    assert.Equal(t, -4, Double(-2))
}
```
