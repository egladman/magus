---
title: "ADR 0065: a test kind is a charm"
order: 65
description: Test kinds are charms on the test target. `integration` runs on every pull request because the CI workflow asks for it, and never in the local default; `e2e` runs only where asked. The `extended` charm is retired and what it selects moves under `integration`. Benchmarks are a target. A charm widens what a target selects or changes its mode; a target is a different piece of work. Each spell gives the two charms their language meaning, and the go spell joins every active kind into one `-tags` value, because go keeps only the last `-tags` it is given.
tags: [adr, decision, charms, testing, ci, spells, go, python]
status: proposed
date: 2026-11-29
supersedes: "the `extended` charm (#329, 02c35c818) and its section in docs/concepts/charms.md"
---

# ADR 0065: a test kind is a charm

Evidence marks: **read** is source read at `5fbe03b6d`, **ran** is a command run on
2026-11-29. Nothing here is built except what pull request 1043 holds, and 1043 is not
merged.

## Context

**The rule this record states.** A charm widens what a target selects or changes its
mode. A target is a different piece of work, with its own cache key, its own limits and
its own place in a plan. The charm page already draws half of it: a charm runs "the
same command with different flags", and a different command or a computed argv is a
target or a spell op (`docs/concepts/charms.md:440-441`, **read**).

**The maintainer's picks.** Test kinds are charms on the test target, not targets: "you
could run integration and e2e charms at the same time". Integration tests run on every
pull request in CI ("that's good coverage"), and not in the local default ("I don't want
to be running [e2e] locally with the default configuration"). "Extended is kind of
vague", so `extended` is retired. Benchmarks are different work and stay a target.

**What `extended` is today** (**read**):

- A reserved built-in charm, `CharmExtended` (`types/charm.go:53-63`), listed in
  `reservedCharms` (`types/charm.go:69`) and described at `types/charm.go:121`.
- In this repository's magusfile it selects two targets: `compress_cgo_test` and
  `completion_test` (`magusfile.buzz:2824-2826`). `compress_cgo_test` runs
  `go test -race -tags liblzma,libzstd ./internal/compress/` (`magusfile.buzz:3589-3596`).
  `completion_test` runs each shell's official image and throws without docker
  (`magusfile.buzz:3410-3425`). The doc's example names, `codec_cgo_test` and
  `container_test`, are illustrations (`docs/concepts/charms.md:145-147`).
- One workflow asks for it: the weekly and hand-dispatched audit runs
  `magus run ci:extended --no-default-charms --concurrency-profile aggressive`
  (`.github/workflows/audit.yaml:11-15`, `104-108`, `141-142`).
- Comments name it: `.github/workflows/release.yaml:188`, `228`, `271` and `324` ("only
  the extended suite tests" the cgo codecs). ADR 0012 cites it in a measurement
  (`docs/decisions/0012-memory-claims-follow-a-measured-curve.md:109`). The charm page
  documents it at `docs/concepts/charms.md:133-175` and in the glossary at
  `docs/concepts/charms.md:559`.

**Why `extended` was built by need, not by kind.** It landed in #329 (`02c35c818`,
2026-09-25: "add the extended charm for tests that need more of the host than the gate").
No ADR introduced it. Its reasoning is the comment on the constant: it was chosen over
test kinds, which "name what a test is rather than what it needs, so the same tier would
need several charms" (`types/charm.go:60-62`). The charm page repeats it: "one charm
covers what `e2e`, `integration` and per-tool names would split into several"
(`docs/concepts/charms.md:162-164`). That objection is answered in section 2.

**Charms stack, and the go flag does not.** Charms are an unordered, additive set
(`docs/concepts/charms.md:196`). Their patches are joined in sorted-name order and applied
as one patch (`docs/concepts/charms.md:204`). magus warns only when two charms edit the
same position (`docs/concepts/charms.md:207`). Go keeps the last `-tags`: `tagsFlag.Set`
empties the list before parsing each value (`$GOROOT/src/cmd/go/internal/work/build.go:384`,
go1.26.11, **read**), and `go help build` documents one comma-separated list. In a scratch
module with files tagged `a` and `b` (**ran**):

| invocation                     | files compiled       |
| ------------------------------ | -------------------- |
| `go list -tags a -tags b`      | `b.go x.go`          |
| `go list -tags a,b`            | `a.go b.go x.go`     |
| `GOFLAGS=-tags=a go list -tags b` | `b.go x.go`       |

So two charms that each `append(["-tags", X])` produce `-tags e2e -tags integration`.
Both add at the end, so no position conflicts and nothing warns, and go compiles only the
integration files. `test:integration,e2e` would quietly run one kind.

**The active set reaches a spell.** `Target.charms` holds "execution charms parsed from
the target:charm suffix" (`types/target.go:118`), and every op builder receives the
`Target` (`internal/spell/gen/types/target.buzz:18`). The go test op today carries only
static patches: `debug` and `cd` (`spells/golang/spell.buzz:293-298`). The active set is
the union of what was named and `default_charms` (`docs/concepts/charms.md:24`).

**The paid targets already keep their tags in the magusfile.** `agent-harness-test` runs
`-tags e2e -run ^TestHosts$` (`magusfile.buzz:3621-3624`) and is `human_only`
(`magusfile.buzz:234-237`). `retrieval-eval-test` runs `-tags retrievaleval`
(`magusfile.buzz:3575-3583`). Neither is in `ci`. Every file in `internal/agent/harness`
is behind `//go:build e2e` (**read**, `git grep '^//go:build'`). Its tests skip a host
that is not signed in (`internal/agent/harness/host_test.go:314`) and run one that is.

**Benchmarks are already a target.** `magus describe target bench` resolves `bench` in 27
projects (**ran**).

**Only `ci` is a required target name.** test, lint and the rest are recommended. The
record has to hold for a workspace that names its test target otherwise, and for one
whose language is not Go. The first such workspace is expected to be Python. Its spell's
`pytest` op carries only `debug` (`spells/python/spell.buzz:139-143`).

**Pull request 1043** (`origin/integration-tests-tagged`, tip `b2bf3eb05`, open, **read**):

- It puts integration tests behind the `integration` build tag. It moves them into
  `*_integration_test.go` files in seven packages, named `TestIntegration*`.
- It adds an `integration-test` target with its own timeout, memory and slots ("Its own
  target so the planner can give it a shard"). Both `ci` paths need it.
- It extends `libs/testpairing/pairing.go` so a tagged test file pairs with its source.

## Decision

Test kinds are charms. Two names are shared: `integration` and `e2e`. Each spell gives
them their language meaning. A magusfile asks for a kind and never spells a build tag or a
marker to get one.

### 1. The rule

A charm widens what a target selects or changes its mode. A target is a different piece of
work, with its own cache key, limits and place in a plan. Under that rule:

- `integration` and `e2e` are charms. `test:integration` is the default suite plus the
  integration tests. `test:integration,e2e` is all three.
- Benchmarks are a target, `bench`. They measure, they do not pass or fail on behavior,
  and they need their own limits.
- `agent-harness-test` and `retrieval-eval-test` stay targets. They are paid or read the
  cache, are human-only or uncached, and run on a person's say.

### 2. Why kinds replace a tier by need

`types/charm.go:60-62` rejected kinds because "the same tier would need several charms".
The maintainer finds `extended` vague and wants kinds that compose. Composition is what
removes the cost that objection named. If `integration` and `e2e` stack, a run that wants
both says `test:integration,e2e`, and nobody needs a third charm for their union.
`extended` names neither what a test is nor what it needs. It names "more than the
default", which every new heavy test joins without saying why.

Both of `extended`'s rules still hold, and they move to the kinds unchanged:

- A test a kind selects fails on a missing tool rather than skipping
  (`docs/concepts/charms.md:167-169`). Asking for `integration` asked for the cgo and
  docker tests.
- A test that spends money or a person's quota is never behind a charm
  (`docs/concepts/charms.md:170-172`). It stays a `human_only` target. Section 5 says what
  this costs the harness's build tag.

### 3. When each runs

| run                                    | default suite | `integration` | `e2e` |
| -------------------------------------- | ------------- | ------------- | ----- |
| `magus run test` on a person's machine | yes           | no            | no    |
| pull request CI                        | yes           | yes           | no    |
| a workflow or a person that asks       | yes           | if asked      | if asked |

The pull request workflow asks for the charm on `ci`. Today it runs
`magus affected ci:gha --plan` (`.github/workflows/ci.yaml:207`), and it becomes
`ci:gha,integration`. Neither kind goes in `default_charms`. A workflow asks for it by name.

### 4. The spell owns the meaning, and joins it into one value

A magusfile reads no test kind. The test op in each spell turns the active kinds into its
language's selection:

| spell op            | `integration`                  | `e2e`                       |
| ------------------- | ------------------------------ | --------------------------- |
| `go:go-test`        | build tag `integration`        | build tag `e2e`             |
| `python:pytest`     | marker `integration`           | marker `e2e`                |
| `rust:cargo-test`   | not decided (Open questions)   | not decided                 |
| `typescript:node-test`, `typescript:vitest`, `buzz:magus-buzz-test` | not decided | not decided |

The go op builds one `-tags` value from `Target.charms` and from the tags the caller passes,
joined with commas, and emits it once. A static per-charm patch cannot do this: two
appends leave go the last one (Context), and two `set`s on one shared element conflict, so
one charm wins with a warning (`docs/concepts/charms.md:207`). This repository needs the
merge too: `compress_cgo_test` passes `-tags liblzma,libzstd` (`magusfile.buzz:3596`) and
becomes an integration test.

Pytest selects by marker the other way round. A plain `pytest` runs marked tests too, so
the op's default deselects every kind (`-m "not integration and not e2e"`), and each
active kind leaves the expression. With both active, the op passes no `-m`. It is the same
shape as go: one value, computed from the set.

### 5. `extended` is retired

`integration` takes over what `extended` selects: `compress_cgo_test` and
`completion_test`. Both need a real environment, a C toolchain and a docker daemon, which
the pull request runner then has to provide. `integration` and `e2e` replace `extended` in
`reservedCharms`, so their names mean one thing in every workspace.

The agent harness has to leave the `e2e` tag before `e2e` is a charm. All of
`internal/agent/harness` is behind `//go:build e2e`, so `go test -tags e2e ./...` would
compile `TestHosts` and run it against every signed-in host on a person's machine. The
harness takes a tag of its own that only `agent-harness-test` passes, as
`retrieval-eval-test` already does with `retrievaleval`.

### 6. Pull request 1043 under this record

| part of 1043                                         | under this record                                                        |
| ---------------------------------------------------- | ------------------------------------------------------------------------ |
| the `integration` build tag and `*_integration_test.go` files | stands                                                          |
| the `testpairing` pairing for tagged test files     | stands                                                                   |
| `TestIntegration*` names and the `-run ^TestIntegration` filter | changes: the tag selects; the name filter goes                |
| a separate `integration-test` target that `ci` needs | changes: `test:integration`; `ci` drops the need, and the workflow asks  |
| `INTEGRATION_TAG` and the `go list` package diff in the magusfile | changes: the go spell owns the tag                          |

### 7. Migration

A later pull request makes these changes:

1. `spells/golang/spell.buzz`: `go-test` reads `integration` and `e2e` from
   `Target.charms` and emits one merged `-tags`. A spell test pins `test:integration,e2e`
   to `-tags e2e,integration` and its merge with a caller's tags.
2. `spells/python/spell.buzz`: `pytest` deselects both kinds by default and drops each
   active kind from the `-m` expression.
3. `types/charm.go`: `CharmExtended` goes; `integration` and `e2e` are reserved and
   described.
4. `magusfile.buzz`: `test` needs `compress_cgo_test` and `completion_test` under
   `integration`. 1043's `integration-test` target and its `ci` needs go.
   `agent-harness-test` passes the harness's own tag.
5. `internal/agent/harness/*.go`: the `e2e` build tag becomes the harness's own tag.
6. `.github/workflows/ci.yaml`: `ci:gha,integration`, on a runner with cgo libraries and
   docker. `.github/workflows/audit.yaml`: the `extended` job goes. `release.yaml`: the
   four comments name `integration`.
7. `docs/concepts/charms.md`: the `extended` section and glossary row become a section on
   test kinds and this rule. CONTRIBUTING says where an integration test goes and how to
   run it.
8. ADR 0012: an amendment notes that `extended` was renamed. Its measurement stands as
   taken.

### 8. The break

`test:extended` and `ci:extended` stop working, with no alias. The changelog line:

```md
### Removed

- **The `extended` charm.** Ask for `integration` instead (`magus run test:integration`,
  `ci:integration`); it selects what `extended` did. `e2e` is a second test kind, and the
  two stack (`test:integration,e2e`). See ADR 0065.
```

### State

| item                                                                 | enforcement                                                         | State            |
| -------------------------------------------------------------------- | ------------------------------------------------------------------- | ---------------- |
| the `integration` build tag on Go integration tests                  | 1043's tagged files and its `testpairing` check                     | in progress (#1043) |
| `go-test` joins active kinds and caller tags into one `-tags`        | a spell test on `test:integration,e2e`                              | planned          |
| `pytest` deselects both kinds by default                             | a spell test on the `-m` expression                                 | planned          |
| `integration` and `e2e` reserved; `extended` removed                 | `types/charm_test.go`                                               | planned          |
| `test` needs the cgo and docker tests under `integration`            | `magus describe target test:integration`                            | planned          |
| the pull request workflow runs `ci:gha,integration`                  | `.github/workflows/ci.yaml`                                         | planned          |
| the agent harness leaves the `e2e` tag                               | `git grep '^//go:build e2e' internal/agent/harness` finds nothing   | planned          |
| `bench` is a target                                                  | `magus describe target bench`                                       | done             |
| the break is recorded                                                | the `changes/unreleased/` note                                      | planned          |

### Principles checked

- [Behavior is code, facts are data](../design/principles/behavior-is-code-facts-are-data.md):
  a kind's meaning is computed in the spell, and a magusfile names only the kind.
- [Told, never guessed](../design/judgment/told-never-guessed.md): CI runs integration
  tests because the workflow asks for the charm. Nothing detects a CI runner.
- [Sit next to the tools](../design/principles/sit-next-to-the-tools.md): the run shows
  one plain `-tags a,b` or `-m` expression a person can paste into go or pytest.
- [magus is its own first consumer](../design/principles/magus-is-its-own-first-consumer.md):
  this repository asks for `integration` the way a Python workspace will.
- [Delete before you add](../design/principles/delete-before-you-add.md) and
  [Break now, hold still later](../design/principles/break-now-hold-still-later.md):
  `extended` goes with no alias.
- [A deliberate break never merges red](../design/principles/a-deliberate-break-never-merges-red.md):
  the break lands with its changelog line and the workflow change in one pull request.
- [Human in the loop](../design/principles/human-in-the-loop.md): paid tests stay
  `human_only` targets, never a charm an agent can add.
- [No silent defaults](../design/judgment/no-silent-defaults.md): a kind that was asked for
  fails on a missing tool. Today's silent loss of one `-tags` is the default this record
  removes.
- [Built for the largest monorepos](../design/principles/built-for-the-largest-monorepos.md):
  the page this strains. 1043 made integration tests a target so the planner could give
  them a shard. As a charm they run inside `test`'s step.

## Alternatives

**Keep `extended`, a tier by need.** It covers the union in one name
(`types/charm.go:60-62`). It lost because the maintainer finds the name vague, and because
composing kinds removes the reason it was chosen. Reopen if kinds cannot be made to
compose in some spell.

**Test kinds as targets** (`integration-test`, `e2e-test`, as 1043 built). Each gets its
own key, limits and shard. It lost to the rule: a kind runs the same tool over a wider
selection. A target per kind also multiplies by every language's test target. Reopen with
a measurement showing that `test:integration` in one step costs pull request CI more than
the shard saved.

**Static per-charm `-tags` patches.** It is the least code. It lost because go keeps only
the last `-tags` (Context, **ran**), and nothing warns. Reopen only if go starts merging
repeated `-tags`.

**`integration` in `default_charms` locally.** It lost to the maintainer's pick: the local
default stays the suite every change pays for.

## Consequences

Every pull request pays for the cgo and docker tests that ran weekly until now. The pull
request runner needs a C toolchain with liblzma and libzstd, and a docker daemon.

A workspace gets kinds that mean the same thing in Go and Python, under whatever its test
target is called. A spell author who adds a test op owes both mappings.

A person running `test:e2e` locally no longer runs paid tests. Only the harness target
does, once it has its own tag.

`integration` no longer has its own shard, timeout and memory. They are `test`'s.

## Open questions

- Whether `Target.charms` holds the `default_charms` union and charms that reach a target
  through `ctx.needs` from `ci:`. `types/target.go:118` says only "parsed from the
  target:charm suffix", and the charm page says `extended` "reaches every target they
  need" (`docs/concepts/charms.md:156-157`) for `ctx.hasCharm`. Not verified for an op's
  `Target`.
- Where the go op sees a caller's `-tags`. A magusfile passes args at the call
  (`magusfile.buzz:3596`), and `goTest(target)` builds the base Command before them. Not
  read: whether the op can merge them or the runtime has to.
- How `cargo-test`, `node-test`, `vitest` and `magus-buzz-test` map the two kinds. Not
  read. Whether cargo merges repeated `--features` is not checked.
- Whether pytest keeps only the last `-m`. Taken from argparse's default `store` action,
  not run. Whether a `-m` naming an unregistered marker warns under `--strict-markers` is
  not checked.
- The cost of `ci:gha,integration` per pull request, and whether the current runners have
  docker and the cgo libraries. Not measured. 1043's `integration-test` limits (25m,
  10240 MB, 4 slots) are evidence that the work is heavy.
- 1043 names its own shard as the reason it is a target. That is evidence against the
  charm form. The pick stands, and the measurement under Alternatives would reopen it.
- The harness's new build tag name. Not picked here.
