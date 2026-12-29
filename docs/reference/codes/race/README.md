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
- [MGS4007](MGS4007.md): source hashes changed without a declared source update.
- [MGS4008](MGS4008.md): one target reads a sibling's output in the same
  step without an ordering constraint. magus rejects the plan before execution.
- [MGS4010](MGS4010.md): a target generates a file in its own cache key.
  The run succeeds but cannot populate the cache.
- [MGS4011](MGS4011.md): a target wrote an undeclared file in its project.
  magus compares the project's files before and after the run.

MGS4002, MGS4007, MGS4008, MGS4010 and MGS4011 run without `--race`.
