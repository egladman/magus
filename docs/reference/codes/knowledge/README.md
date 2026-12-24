---
title: Knowledge-graph diagnostics
page_type: overview
description: Landing page for MGS7xxx diagnostics that flag ambiguities the knowledge-graph extractor hits while building the deterministic graph, such as a buzz import that resolves to no file or a doc that cites an unregistered diagnostic code.
tags:
  [knowledge graph, diagnostics, error codes, MGS7xxx, extraction, buzz, docs]
---

# Knowledge-graph diagnostics

When magus cannot resolve a dependency or declaration, it records the
ambiguity on the affected graph node. Run `magus explain <node>` to inspect
the diagnostic. The build can still succeed.

## Codes

- [MGS7001](MGS7001.md): a buzz import resolves to no scanned file and is not a
  compiled-in module, so it becomes an inferred edge to the literal path.
- [MGS7002](MGS7002.md): a doc page cites an `MGS####` code that is not
  registered, so no edge can link the mention to a real diagnostic node.
- [MGS7003](MGS7003.md): `magus diff` could not bring the symbol index current
  for a project the change touched, so the conformance checks did not run. This
  one is reported as an error in place of their findings, not as an attribute.
- [MGS7007](MGS7007.md): `magus query` filters on a `kind=` value that names no
  node kind. The query is refused rather than answered as absent.
- [MGS7008](MGS7008.md): a node or edge attribute value passed the 64 KiB cap and was
  cut, so a value that encodes JSON or a list no longer parses.
