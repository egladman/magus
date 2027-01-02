---
title: Tests live in the package
description: Declare a test in the package it tests, not in `foo_test`.
tags: [go]
for: taste
caught: [testpairing, code-follows-mined-precedents]
origin: a correction from the maintainer
---

# Tests live in the package

The test sits outside the package and sees only what is exported:

```go
// file: double.go
package example

func Double(n int) int { return n * 2 }
// file: double_test.go
package example_test

import (
    "testing"

    "github.com/egladman/magus/example/tests-live-in-the-package/wrong"
    "github.com/stretchr/testify/assert"
)

func TestDouble(t *testing.T) {
    assert.Equal(t, 4, example.Double(2))
}
```

```text
testpairing: test file declares `package example_test`; put it in `package example` with the code it tests. If that closes an import cycle - the test needs a package that imports example back - move the test to the package that already sits above both, or keep the external package with a //nolint:testpairing naming the cycle.
```

## Why

Code gets exported only so that the outside test can reach it. That makes the test
decide what the package offers.

## Resolution

```go
// file: double.go
package example

func Double(n int) int { return n * 2 }
// file: double_test.go
package example

func TestDouble(t *testing.T) {
    assert.Equal(t, 4, Double(2))
}
```

Two cases stay outside: a documented example, and a test that would close an import
cycle.
