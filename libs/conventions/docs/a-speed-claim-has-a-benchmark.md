---
title: A speed claim has a benchmark
description: Put a benchmark beside code that exists to be fast, and quote its numbers.
tags: [go]
for: any
caught: [benchbeside]
origin: the contributing guide, and the design page on measuring
---

# A speed claim has a benchmark

The comment claims a gain that nobody can check:

```go
func Join(lines []string) string {
    // optimization: one buffer for all the lines avoids an allocation each.
    var b strings.Builder
    for _, line := range lines {
        b.WriteString(line)
    }
    return b.String()
}
```

```text
benchbeside: this optimization: comment is an optimization with no Benchmark in a-speed-claim-has-a-benchmark/wrong: add one beside it, or exempt the package with a reason
```

## Why

Fast code is often harder to read. Without a number, nobody can tell whether it
still pays for that after the next Go release.

## Resolution

Add the benchmark that shows it:

```go
// file: join.go
func Join(lines []string) string {
    // optimization: one buffer for all the lines avoids an allocation each.
    var b strings.Builder
    for _, line := range lines {
        b.WriteString(line)
    }
    return b.String()
}
// file: join_test.go
func BenchmarkJoin(b *testing.B) {
    lines := []string{"one", "two", "three"}
    for b.Loop() {
        Join(lines)
    }
}
```
