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

- [MGS7001](MGS7001.md): a Buzz import matches neither a scanned file nor a
  built-in module. The graph infers an edge to the literal path.
- [MGS7002](MGS7002.md): a page cites an unregistered `MGS####` code.
  The graph cannot link the citation to a diagnostic.
- [MGS7003](MGS7003.md): `magus diff` could not update an affected project's
  symbol index. It reports an error in place of conformance findings.
- [MGS7007](MGS7007.md): `magus query` rejects an unknown `kind=` value.
- [MGS7008](MGS7008.md): a node or edge attribute exceeded 64 KiB.
  Truncation can leave JSON or lists unreadable.
