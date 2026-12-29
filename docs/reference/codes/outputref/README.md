---
title: Output-reference diagnostics
page_type: overview
description: Landing page for MGS8xxx diagnostics that flag problems resolving a target-output reference id with magus query, such as a ref that aged out of the cache, an ambiguous prefix, or a malformed ref passed to a ref-only flag.
tags: [output refs, diagnostics, error codes, MGS8xxx, query, cache]
---

# Output-reference diagnostics

Use `magus query output <ref>` to retrieve a run's captured output.
If lookup fails, check whether the reference is complete, matches more
than one run, or has expired.

## Codes

- [MGS8001](MGS8001.md): no stored output matches this valid ref.
  Check for a typo or an expired cache entry.
- [MGS8002](MGS8002.md): the prefix matches multiple outputs. Use a longer prefix.
- [MGS8003](MGS8003.md): `magus query output` received a malformed ref.
- MGS8005: a replayed log names paths outside the current checkout.
  A notice identifies paths under the original checkout. An error leaves the run result unchanged.
