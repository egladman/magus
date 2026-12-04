---
title: "ADR 0070: a started session is a worker while it holds a lease"
order: 70
description: A session another session started is a worker while it holds a lease and a root while it holds none. Role stays a function of the live lease, never of how the caller was started or which host started it. stop-unfiled and the holder_stopped stamp follow the lease, a message's addressee resolves by its spawn record and then by the binding filed under the harness's own session id, and magus never refuses, holds or delays a message.
tags: [adr, decision, guard, jobs, sessions, leases]
status: accepted (partly implemented)
date: 2026-12-03
---

# ADR 0070: a started session is a worker while it holds a lease

## Context

The harness gaps audit of 2026-12-03 (lead L2 and gap 3) found a session started by
another session read as a root by magus and as a worker by its starter. No job row was
made for it, so no lease rule applied and `job wait` could not grade it.

Four places keyed on "is a subagent" (the host's agent id) where they meant "holds a
lease":

- `stop-unfiled` fired only at a subagent's stop, so a leased main thread was never held.
- `endStoppedSession` stamped `holder_stopped` only for a subagent, so a leased main
  thread that ended a turn left its row reading `running holder_stopped=0`.
- The `background-left` exemption for a `job exec --timeout` wait followed the agent id.
- `coldContinuation` treated any addressee with no spawn record as a cold worker. A
  session id never has one, so every message to a peer session asked for approval. One
  reply sat 37 minutes at a prompt in a session nobody watched, and the starter told the
  person twice that the session was waiting on a question.

## Decision

- Role is what `actingRole` computes: no lease is root, a lease is worker, an
  integrating lease is integrator. How the caller was started is history and never
  decides it. There is no fourth role.
- `stop-unfiled` refuses the first stop of any lease holder whose row has no filed
  result, subagent or not. A stop that waits on its own `magus job exec --timeout` run
  passes with advice naming the run and its deadline, and the row is not stamped.
- `holder_stopped` is stamped for any lease holder whose stop stands and who is not
  waiting on a bounded run.
- A message's addressee resolves by its spawn record, else by the binding filed under
  the harness's own session id, the one on the session's hook calls. An app's own id for
  the same session, such as the desktop app's `local_<id>`, matches no binding. It would
  need a recorded mapping, and magus never guesses one.
- magus never refuses, holds or delays a message, for any role and in either direction
  ([refusals](../design/refusals.md)). `continue-cold-worker` is removed.
- The holder's state (filed, waiting with its run and deadline, stopped with nothing
  filed, working) is derived from the row and the holder's transcript, never stored.

| item                                                          | State                                   |
| ------------------------------------------------------------- | --------------------------------------- |
| `stop-unfiled` and `holder_stopped` by lease                  | done                                    |
| addressee by the binding on the harness session id            | done                                    |
| messages never refused; `continue-cold-worker` removed        | done                                    |
| the holder's state, derived (`HolderState`)                   | done                                    |
| the holder's state printed by `describe job` and `job wait`   | done                                    |
| deleting the `startSessionTool` exemption                     | not built (waits for a separate ruling) |
| recording a mapping from an app's session id to the harness's | not built                               |

### Principles checked

- [Verdicts are provenance-blind](../design/principles/verdicts-are-provenance-blind.md):
  the role follows the live lease, not the path that started the caller.
- [A harness is not an agent thing](../design/principles/a-harness-is-not-an-agent-thing.md):
  no host's tool name or transport decides the role.
- [No silent defaults](../design/judgment/no-silent-defaults.md): an unmapped app id
  resolves to no row rather than a guessed one.
- [The outer harness stays outside](../design/judgment/the-outer-harness-stays-outside.md):
  magus judges what a session does and never what it says to another.

## Alternatives

### A fourth role for a started session

- Why it lost: every role-keyed rule, every workspace Buzz rule and every consumer's
  policy gains a column, and the role is defined by one host's transport.
- Evidence: on OpenCode every child is a session, so the role would swallow workers;
  Cursor's stop event cannot tell a session from a subagent.
- Reopen if a host appears whose started sessions cannot take a lease.

### A root with a parent pointer

- Why it lost: a root has no write paths, so every worker rule (scope, the build ban,
  background runs) would be restated for it.
- Reopen if a started session needs to own a goal, a budget and integration itself.

### Matching `local_<id>` to a binding by its shape

- Why it lost: it is a guess, and wrong the first time two id spaces collide.
- Reopen when a host reports both ids on one event, so the mapping can be recorded.

## Consequences

- A leased main thread meets `stop-unfiled` once per turn end while its result is
  unfiled.
- A message to a session whose row exited carries advice saying so; it is never held.
- Sessions should start in the same permission mode: the host itself holds a
  cross-session message between sessions in different modes, which magus cannot change.

## Open questions

- When must an agent-started session name a row, which decides the `startSessionTool`
  exemption?
- Where a mapping from an app's session id to the harness's would come from on hosts
  that report only one of them.
