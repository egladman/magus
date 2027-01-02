---
title: One test method per case
description: Write one named suite method for each case, not a table of cases in a loop.
tags: [go]
for: taste
caught: []
origin: corrections from the maintainer
---

# One test method per case

The cases are rows, and the loop is the test:

```go
// file: double.go
func Double(n int) int { return n * 2 }
// file: double_test.go
func TestDouble(t *testing.T) {
    for _, c := range []struct {
        name    string
        n, want int
    }{
        {"zero", 0, 0},
        {"negative", -2, -4},
    } {
        t.Run(c.name, func(t *testing.T) {
            assert.Equal(t, c.want, Double(c.n))
        })
    }
}
```

## Why

A table grows columns that only one row uses. A named method says what it proves and
can be run, moved or deleted alone.

## Resolution

Name each case:

```go
// file: double.go
func Double(n int) int { return n * 2 }
// file: double_test.go
type DoubleSuite struct{ suite.Suite }

func TestDoubleSuite(t *testing.T) { suite.Run(t, new(DoubleSuite)) }

func (s *DoubleSuite) TestZeroStaysZero() { s.Equal(0, Double(0)) }

func (s *DoubleSuite) TestANegativeStaysNegative() { s.Equal(-4, Double(-2)) }
```
