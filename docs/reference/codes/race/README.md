---
title: Race diagnostics
page_type: overview
description: Landing page for MGS4xxx race condition diagnostics emitted by the magus race detector across static, watch, and replay modes.
tags:
  [
    race,
    diagnostics,
    error codes,
    MGS4xxx,
    concurrency,
    determinism,
    watch,
    replay,
  ]
---

# Race diagnostics

magus checks for overlapping output declarations when it builds the graph.
To investigate a failure that depends on run order, enable additional
checks on the affected target.

- `magus run build --race=watch` watches file access while the build runs.
- `magus run build --race=replay` runs the work again to detect differences.
- `magus run build --race=watch,replay` enables both checks.

## Codes

- [MGS4001](MGS4001.md): filesystem race condition.
- [MGS4002](MGS4002.md): declared output overlap.
- [MGS4003](MGS4003.md): non-deterministic output.
- [MGS4004](MGS4004.md): potential undeclared dependency.
- [MGS4005](MGS4005.md): environmental drift.
- [MGS4006](MGS4006.md): stale generated output.
- [MGS4007](MGS4007.md): undeclared source modified. Always on, like `MGS4002`,
  and needs no `--race`: the comparison is between two hashes of the declared
  source set, which every run computes anyway.
- [MGS4008](MGS4008.md): a target reading what a target beside it writes, inside
  one step, with nothing ordering them. Always on and needs no `--race` either,
  and unlike every other code here it is decided before the run starts: it reads
  declarations, so it refuses the plan rather than reporting the damage.
- [MGS4010](MGS4010.md): a target whose key reads a file its own run generates,
  so it succeeds and is never cached. Always on.
- [MGS4011](MGS4011.md): a target that wrote a file in its project that no
  target declares. Always on, and needs no `--race`: the run stamps its
  project's files before and after.
