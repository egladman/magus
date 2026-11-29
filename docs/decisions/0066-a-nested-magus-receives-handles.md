---
title: "ADR 0066: a nested magus receives handles, never the host's state"
order: 66
description: A magus started by another magus is handed what it needs by environment or inherited descriptor, the way GNU Make hands a sub-make MAKEFLAGS and the jobserver. It is never granted magus's state directory or socket directory. This replaces the grant pull request 1041 proposed, and lists each item a nested magus is handed or goes without.
tags: [adr, decision, sandbox, nesting, broker, jobserver]
status: accepted (partly implemented)
date: 2026-11-29
---

# ADR 0066: a nested magus receives handles, never the host's state

Evidence marks: **read** is source read at `a85fc096e` plus this branch, **ran** is a
narrow `go-test` run on darwin. Nothing was run on Linux with landlock.

## Context

A target or a `magus buzz` script runs a nested magus through `magus\cmd`. Under a
sandbox on Linux that nested magus reported four warnings in a merge-queue gate: no
sealing key, no session record, no guard policy snapshot, no broker. Pull request 1041
answered them by granting the nested magus read and write on `$XDG_STATE_HOME/magus` and
the socket directory, in `sandbox.FromConfig`, which every sandboxed run on every host
builds (**read**).

Those two directories are the ones the sandbox was built to withhold:

- The sealing key `buzz-bytecode.key` authenticates compiled chunks and the guard's
  policy snapshot (`internal/interp/runtime.go`). It is an HMAC key, so a reader can
  forge.
- The lease marker and job store sit in the state directory because a confined run
  cannot rewrite them there ([sandbox](../concepts/sandbox.md#a-lease-narrows-it-further)).
- The socket directory holds every invocation's `<socket>.token` and the broker's
  handshake file; withholding them is what stops a confined child from driving another
  process's socket ([sandbox](../concepts/sandbox.md#the-proc-socket-is-withheld-and-tokened-independent-of-the-sandbox-mode)).
- The state directory also holds the operator token, `tokens.d`, sessions, heartbeats,
  the queue and work records (`internal/auth/store.go`, **read**).

`magus\cmd` runs whatever `CommandOptions.binary` names under the nested policy
(`std/command.go`), so "only the nested magus gets it" meant any executable a script
names.

The grant also panicked: `sockdir.Dir()` creates and verifies a directory inside
`FromConfig`, which returns an error, and panics on a group-accessible socket directory.

### Prior art

The review fetched each tool's own documentation on 2026-11-29.

| tool            | sandboxes actions | nested invocation's state           | how it reaches the parent                    |
| --------------- | ----------------- | ----------------------------------- | -------------------------------------------- |
| GNU Make        | no                | none exists                         | jobserver named in `MAKEFLAGS`, fifo or fds  |
| Cargo           | no                | shared `CARGO_HOME`                 | jobserver named in `CARGO_MAKEFLAGS`         |
| Bazel           | yes               | scratch under `TEST_TMPDIR`         | does not                                     |
| Buck2           | yes               | its own isolation directory         | does not, unless sharing is opted into       |
| Nix             | yes               | none of its own                     | a per-build socket the parent serves         |

- Make, node Variables/Recursion: values reach a sub-make "through the environment by
  explicit request", and `MAKELEVEL` changes level by level.
- Make, node Job Slots: make "will provide information necessary for accessing the
  jobserver through the environment to its children, in the MAKEFLAGS environment
  variable". Node POSIX Jobserver: `--jobserver-auth=R,W` names inherited descriptors,
  and a child that finds them closed was not thought "a recursive make invocation".
- Cargo, build scripts: "Each build script inherits one job slot from Cargo";
  `CARGO_MAKEFLAGS` "Contains parameters needed for Cargo's jobserver implementation".
- Nix, `restricted-store.cc`: the nested Nix gets "A wrapper around LocalStore that only
  allows building/querying of paths that are in the input closures of the build".

None of them grants a nested invocation write on the host daemon's own state directory.

## Decision

A nested magus receives handles, never the host's state. The parent hands down each
thing the child needs by environment or inherited descriptor, created and owned by the
parent. Where the child has no handle it goes without on purpose. A nested magus is
never granted magus's state directory or socket directory, never starts a broker, and
never receives the sealing key.

### 1. The grant is removed

`PolicyOptions.StateDir`, `SocketDir`, `magusDirs` and the `sockdir.Dir()` call in
`FromConfig` are gone, so `FromConfig` neither creates the socket directory nor panics.
`NestedMagusHandedNoStateSuite` (`internal/sandbox/workspace_test.go`) pins that no rule
in a nested magus's ruleset, the list the launcher hands landlock, reaches the sealing
key, the job store or the broker's handshake, and that the binding checks refuse them.

### 2. What the parent hands down

| item                    | what the child needs                         | mechanism                                         | name                                   | State                    |
| ----------------------- | -------------------------------------------- | ------------------------------------------------- | -------------------------------------- | ------------------------ |
| itself and its depth    | the running binary, the recursion depth      | environment, every child                          | `MAGUS`, `MAGUS_LEVEL`                 | done                     |
| invocation ancestry     | which invocations it runs under              | environment, every child                          | `MAGUS_INVOCATION_ANCESTORS`           | done                     |
| capacity                | the step's slots                             | inherited pipe, named in the environment          | `MAKEFLAGS`, `CARGO_MAKEFLAGS`         | done                     |
| Go width                | the step's slots for the Go toolchain        | environment                                       | `GOMAXPROCS`, `GOFLAGS -p`             | done                     |
| the parent's pool       | a socket to forward adoptable calls to       | environment, a recursive magus only               | `MAGUS_PROC_SOCKET`, `MAGUS_PROC_TOKEN` | done                     |
| the lease               | the job it acts under                        | environment, rebuilt from the context             | `BAGGAGE` `magus.lease=`               | done                     |
| sandbox mode            | the floor it must run under                  | environment, written after the caller's overrides | `MAGUS_SANDBOX`                        | done                     |
| broker policy           | the policy the parent resolved, flag or not  | environment, written after the caller's overrides | `MAGUS_BROKER`                         | done                     |
| cache, history, state   | where the parent's cache and history live    | environment, sandboxed children only; locates     | `MAGUS_CACHE_DIR`, `MAGUS_CACHE_WRITE_ENABLED`, `MAGUS_HISTORY_PATH`, `XDG_STATE_HOME` | done |

`spawn.WithBrokerPolicy` carries the resolved policy on the context, and `childEnv`
writes it, as it writes the sandbox mode from the policy. A child the kernel confines is
handed `off`: it cannot read the broker's handshake file, so it holds no handle to the
broker, and its capacity is the seat its parent claimed. A merge-queue hook in a
candidate's box is handed `off` over the queue's own policy.

### 3. What a nested magus goes without

| item                   | decision                                                                                  | State                                   |
| ---------------------- | ----------------------------------------------------------------------------------------- | --------------------------------------- |
| broker                 | never starts one (`brokerAtStartup`, one debug line); uses a live one it can reach         | done                                    |
| sealing key and chunks | compiles its magusfiles again; is never handed the key                                     | done (the warning is not yet quieted)   |
| session record         | records none; the session belongs to the top-level run, which records the step            | not built (path refused to this change) |
| guard policy snapshot  | goes without; the policy the parent resolved could be handed as a read-only descriptor     | not built (path refused to this change) |

The recompile and the snapshot still log their warnings today: the sites are
`internal/interp/runtime.go` and `internal/guard/policy.go`, held by another job. The
session sink is `cmd/magus/journal_hook.go`.

### 4. The merge-queue gate

The gate keeps the broker off. A queue run says once that capacity is not arbitrated in
its gates, where it said so once per candidate. `GateBrokerSuite` pins one line for two
candidates and `off` in each box under a queue that requires the broker.

### Principles checked

- [What we do not build is the product](../design/principles/what-we-do-not-build.md):
  writing the lease marker or reading the sealing key from inside a sandbox stays
  impossible.
- [Inform people, contain the engine](../design/principles/inform-people-contain-the-engine.md):
  the sandbox keeps its guardrail; the four warnings are answered by handing down, not
  by loosening it.
- [Capability is not a reason](../design/principles/capability-is-not-a-reason.md): the
  failure removed was four warnings and a recompile, which a host-wide grant does not
  justify.
- [No silent defaults](../design/judgment/no-silent-defaults.md): a nested magus that
  goes without says so once, at debug level, and a top-level run with the broker off
  says so at info.
- [Told, never guessed](../design/judgment/told-never-guessed.md): the child follows the
  policy its parent hands it rather than resolving its own.
- [Friction that carries meaning](../design/principles/friction-that-carries-meaning.md):
  the per-gate line repeated one sentence per candidate; it is said once per queue run.

## Alternatives

### Grant the state and socket directories to a nested magus

Pull request 1041. It lost because the grant is by directory, not by need: it reaches
the sealing key, every proc token and the lease marker on every host, not only in a
gate, and through any binary a script names. Evidence: the review of 1041, part 2.
Reopen only if a nested magus needs a record that no handle can carry.

### Grant the state directory only where it is scratch

The queue's box sets `XDG_STATE_HOME` inside the candidate's box, so a grant there would
reach only scratch. It lost because it keeps a directory grant in the sandbox for one
caller, and the gate needs nothing from that directory once the broker is off and the
key is not handed down. Reopen if the gate's recompile cost is measured and matters.

### Hand down the broker's handshake

The handshake value could travel beside `MAGUS_PROC_TOKEN`, so a confined nested magus
claims from the host broker. It lost because it hands down a credential to the host's
broker where the seat the parent claimed already bounds the step. Reopen if a nested
magus's own steps are measured to overrun the seat.

### Seal chunks with a key pair

The top-level holds a private key and the nested magus gets the public half, so it can
verify chunks it cannot forge. It lost because it changes the chunk format to save a
recompile nobody has measured. Reopen when the nested compile cost is measured.

## Consequences

- A nested magus under a confined sandbox compiles every magusfile again. Its cost is
  not measured.
- A nested magus outside a confined sandbox still reaches the host broker when one is
  live, and no longer starts one. A nested `broker: required` run with no live broker
  refuses (MGS3022) where it once started one.
- `MAGUS_BROKER` set in a target's environment no longer reaches a child of a run: the
  parent's resolved policy is written over it.
- A nested magus is not a jobserver client. Its own concurrency is its own, inside the
  slots and GOMAXPROCS its seat hands it.

## Open questions

- A nested magus under a lease narrows its sandbox from the job store, which a confined
  child cannot read (`sandbox.NarrowToLease` refuses an unreadable store). Whether the
  parent should hand down the resolved write boundary instead is not decided; the
  kernel already holds the child to the parent's narrowed domain.
- The proc socket pair's names are arbitrary. `MAGUS_PROC_SOCKET` to `MAGUS_JOBSERVER`
  and `MAGUS_PROC_TOKEN` to `MAGUS_JOBSERVER_AUTH` is proposed, not made:
  `benchmarks/bench.sh` sets the first.
- `CommandOptions.binary` lets a script choose what runs under the nested policy and
  receives the parent's proc token.
