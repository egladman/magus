---
title: "ADR 0066: a nested magus receives handles, never the host's state"
order: 66
description: A magus started by another magus receives from its parent a handle to each thing it needs, by environment or inherited descriptor, and is never granted magus's state directory or socket directory. This replaces the grant pull request 1041 proposed, says what the proc socket, the jobserver pipe and the broker each are, and lists each item a nested magus is handed or goes without.
tags: [adr, decision, sandbox, nesting, broker, jobserver]
status: accepted
date: 2026-11-29
---

# ADR 0066: a nested magus receives handles, never the host's state

Evidence marks: **read** is source read at `a85fc096e` plus this branch, **ran** is a
narrow `go-test` run on darwin. Line numbers are this branch's. Nothing was run on Linux
with landlock.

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
  handshake file. Withholding them stops a confined child from driving another process's
  socket ([sandbox](../concepts/sandbox.md#the-proc-socket-is-withheld-and-tokened-independent-of-the-sandbox-mode)).
- The state directory also holds the operator token, `tokens.d`, sessions, heartbeats,
  the queue and work records (`internal/auth/store.go`, **read**).

`magus\cmd` runs whatever `CommandOptions.binary` names under the nested policy
(`std/command.go`), so "only the nested magus gets it" meant any executable a script
names.

The grant also panicked: `sockdir.Dir()` creates and verifies a directory inside
`FromConfig`, which returns an error, and panics on a group-accessible socket directory.

### Three distinct things a parent shares

A nested magus meets three mechanisms that each coordinate processes. They are distinct,
and none stands for another (**read**).

- **The proc socket** is the parent's proc server: a per-process pool a magus starts
  when no live server is reachable (`cmd/magus/main.go:909-924`), or the `magus server`
  socket a top-level command adopted (`main.go:731-737`). The parent sets
  `MAGUS_PROC_SOCKET` and `MAGUS_PROC_TOKEN` in its own environment at those lines
  (`internal/proc/proto.go:15-23`: "Set by magus, never by a person"). `childEnv` strips
  both from every child (`internal/proc/spawn/exec.go:383-386`, `:433`), and
  `magus\cmd` puts them back for a recursive magus only (`std/command.go:140-151`). A
  nested magus forwards its whole command line over the socket (`main.go:740-753`,
  `internal/proc/client.go:20-26`), and the parent runs an adoptable command in its own
  process. Only a command the parent refuses to adopt runs in the nested process.
- **The jobserver pipe** is a pair of inherited descriptors holding one step's slots
  less one (`internal/proc/spawn/jobserver.go:15-17`, `:53`, `:170`). It exists so that
  make, cargo and any other client of GNU make's protocol under a step run no more jobs
  between them than the step was seated with. It is named in `MAKEFLAGS` and
  `CARGO_MAKEFLAGS` (`jobserver.go:84-90`, `exec.go:443-451`) because those are the
  variables GNU make and Cargo's jobserver crate read; the names are theirs. magus itself
  reads neither.
- **The broker** is the per-user process that holds the host's capacity, slots and
  declared memory, and the services every magus on the host shares (`types/broker.go:5-7`).
  It arbitrates across every magus process of one user on one machine. A run reaches it
  at `broker-<protocol>.sock` in the socket directory (`broker/listen.go:54-58`) after
  reading its handshake file there, and claims admission through it (`services.go:30-61`,
  `cmd/magus/admit.go:13`).

### Prior art

The review fetched each tool's own documentation on 2026-11-29. The principle they share
is that a child receives a handle from its parent, never the parent's state.

| tool     | sandboxes actions | nested invocation's state   | how it reaches the parent              |
| -------- | ----------------- | --------------------------- | -------------------------------------- |
| GNU Make | no                | none exists                 | a handle the parent names in its env   |
| Cargo    | no                | shared `CARGO_HOME`         | a handle the parent names in its env   |
| Bazel    | yes               | scratch under `TEST_TMPDIR` | does not                               |
| Buck2    | yes               | its own isolation directory | does not, unless sharing is opted into |
| Nix      | yes               | none of its own             | a per-build socket the parent serves   |

- Make, node Variables/Recursion: values reach a sub-make "through the environment by
  explicit request". Node Job Slots: make passes its children the "information
  necessary for accessing the jobserver through the environment".
- Cargo, build scripts: "Each build script inherits one job slot from Cargo".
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
`TestANestedMagusReachesNeitherMagusStateNorSockets` (`sandbox_test.go`) pins the same
through `ApplySandbox`.

### 2. What the parent hands down

| item                  | what the child needs                        | mechanism                                         | name                                                                                   | State |
| --------------------- | ------------------------------------------- | ------------------------------------------------- | -------------------------------------------------------------------------------------- | ----- |
| itself and its depth  | the running binary, the recursion depth     | environment, every child (`exec.go:615`)          | `MAGUS`, `MAGUS_LEVEL`                                                                 | done  |
| invocation ancestry   | which invocations it runs under             | environment, every child                          | `MAGUS_INVOCATION_ANCESTORS`                                                           | done  |
| the proc socket       | the parent's pool, to forward its command   | environment, a recursive magus only               | `MAGUS_PROC_SOCKET`, `MAGUS_PROC_TOKEN`                                                | done  |
| the jobserver pipe    | the step's slots, for make and cargo        | inherited descriptors, named in the environment   | `MAKEFLAGS`, `CARGO_MAKEFLAGS`                                                         | done  |
| Go width              | the step's slots for the Go toolchain       | environment                                       | `GOMAXPROCS`, `GOFLAGS -p`                                                             | done  |
| the lease             | the job it acts under                       | environment, rebuilt from the context             | `BAGGAGE` `magus.lease=`                                                               | done  |
| sandbox mode          | the floor it must run under                 | environment, written after the caller's overrides | `MAGUS_SANDBOX`                                                                        | done  |
| broker policy         | the policy the parent resolved, flag or not | environment, written after the caller's overrides | `MAGUS_BROKER`                                                                         | done  |
| cache, history, state | where the parent's cache and history live   | environment, sandboxed children only; locates     | `MAGUS_CACHE_DIR`, `MAGUS_CACHE_WRITE_ENABLED`, `MAGUS_HISTORY_PATH`, `XDG_STATE_HOME` | done  |
| the withheld state    | that its state directory is out of reach    | environment, written after the caller's overrides | `MAGUS_STATE_WITHHELD`                                                                 | done  |

`spawn.WithBrokerPolicy` carries the resolved policy on the context, and `childEnv`
writes it (`exec.go:456-458`), as it writes the sandbox mode from the policy. A child
the kernel confines is handed `off`: it cannot read the broker's handshake file, so it
holds no handle to the broker, and its capacity is the seat its parent claimed. A
merge-queue hook in a candidate's box is handed `off` over the queue's own policy.

`MAGUS_STATE_WITHHELD` is a notice, not a handle. `childEnv` writes it when the kernel
confines the child and the policy does not let the child read its state directory. A
child whose own state directory is the one named leaves the sealing key unopened. An
unreadable state directory with no notice is a fault, and still warns. Confinement
stacks, so a magus that was told tells every process it starts. A merge-queue hook is
granted its box's home, so it is not told.

### 3. What a nested magus goes without

| item                   | decision                                                                                   | State |
| ---------------------- | ------------------------------------------------------------------------------------------ | ----- |
| broker                 | never starts one (`brokerAtStartup`, one debug line); uses a live one it can reach         | done  |
| session record         | records none (`withInvocationJournal`, one debug line); the top-level run records the step | done  |
| sealing key and chunks | compiles its magusfiles again (one debug line); is never handed the key                    | done  |
| guard policy snapshot  | goes without (one debug line)                                                              | done  |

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
verify chunks it cannot forge. It lost because it changes the chunk format to save about
0.2s per nested run. Reopen if a workspace's nested compiles cost it more than that.

## Consequences

- A nested magus under a confined sandbox compiles every magusfile again. A nested
  `magus ls` in this repository took about 0.98s confined and 0.78s with the sandbox off
  (**ran**, darwin, 2026-12-12).
- A nested magus outside a confined sandbox still reaches the host broker when one is
  live, and no longer starts one. A nested `broker: required` run with no live broker
  refuses (MGS3022) where it once started one.
- `MAGUS_BROKER` set in a target's environment no longer reaches a child of a run: the
  parent's resolved policy is written over it.
- A nested magus's own target results are no longer in `magus session`; the step that
  ran it is.
- A nested magus is not a jobserver client. Its own concurrency is its own, inside the
  slots and GOMAXPROCS its seat hands it.

## Open questions

- A nested magus under a lease narrows its sandbox from the job store, which a confined
  child cannot read (`sandbox.NarrowToLease` refuses an unreadable store). Whether the
  parent should hand down the resolved write boundary instead is not decided; the
  kernel already holds the child to the parent's narrowed domain.
- `CommandOptions.binary` lets a script choose what runs under the nested policy and
  receives the parent's proc token.
