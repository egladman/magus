---
title: Services diagnostics
page_type: overview
description: Landing page for MGS5xxx diagnostics that flag problems with long-running service ops, such as near-duplicate services that should be shared instead of run as separate processes.
tags: [services, diagnostics, error codes, MGS5xxx, service op, doctor, sharing]
---

# Services diagnostics

Check how the target starts and stops the process. A command must finish
on its own. A [service](../../../concepts/operations.md) must remain in
the foreground so magus can supervise it.

## Codes

- [MGS5001](MGS5001.md): near-duplicate services that will run as separate processes.
- [MGS5002](MGS5002.md): a service op detaches, breaking foreground supervision.
- [MGS5003](MGS5003.md): a command op runs a watcher and never exits.

MGS5004 was retired in 2026-09. It refused `--detach` when no server was running
to hand the run to; `--detach` now starts the run as its own session writing to
a log file, and needs no server. The number is not reused.
