---
title: "ADR 0065: a test kind is a charm"
order: 65
description: Test kinds are charms on the test target. `integration` runs on every pull request because the CI workflow asks for it, and never in the local default; `e2e` runs only where asked. The `extended` charm is retired and what it selects moves under `integration`. Benchmarks are a target. A charm widens what a target selects or changes its mode; a target is a different piece of work. Each spell gives the two charms their language meaning and declares the flags its tool keeps only the last of, and the runner joins each such flag into one value.
tags: [adr, decision, charms, testing, ci, spells, go, python]
status: accepted
date: 2026-11-29
supersedes: "the `extended` charm (#329, 02c35c818) and its section in docs/concepts/charms.md"
---

# ADR 0065: a test kind is a charm

Evidence marks: **read** is source read at `5fbe03b6d` (main) or at `8bb6faec7` (pull
request 1048), **ran** is a command run on 2026-11-29. The charms and the join are in
pull request 1048, and the name normalizer change is in pull request 1047. Neither is
merged.

## Context

**The rule this record states.** A charm widens what a target selects or changes its
mode. A target is a different piece of work, with its own cache key, its own limits and
its own place in a plan. The charm page already draws half of it: a charm runs "the same
command with different flags", and a different command or a computed argv is a target or
a spell op (`docs/concepts/charms.md:440-441`, **read**).

**The maintainer's picks.** Test kinds are charms on the test target, not targets: "you
could run integration and e2e charms at the same time". Integration tests run on every
pull request in CI ("that's good coverage"), and not in the local default ("I don't want
to be running [e2e] locally with the default configuration"). "Extended is kind of
vague", so `extended` is retired. Benchmarks are different work and stay a target.

**What `extended` is today** (**read**, main):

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
(`docs/concepts/charms.md:162-164`). Section 2 answers that objection.

**Charms stack, and the go flag does not.** Charms are an unordered, additive set
(`docs/concepts/charms.md:196`). Their patches are joined in sorted-name order and applied
as one patch (`docs/concepts/charms.md:204`). magus warns only when two charms edit the
same position (`docs/concepts/charms.md:207`). Go keeps the last `-tags`: `tagsFlag.Set`
empties the list before parsing each value (`$GOROOT/src/cmd/go/internal/work/build.go:384`,
go1.26.11, **read**), and `go help build` documents one comma-separated list. In a scratch
module with files tagged `a` and `b` (**ran**):

| invocation                        | files compiled   |
| --------------------------------- | ---------------- |
| `go list -tags a -tags b`         | `b.go x.go`      |
| `go list -tags a,b`               | `a.go b.go x.go` |
| `GOFLAGS=-tags=a go list -tags b` | `b.go x.go`      |

So two charms that each `append(["-tags", X])` produce `-tags e2e -tags integration`.
Both add at the end, so no position conflicts and nothing warns, and go compiles only the
integration files. Without a join, `test:integration,e2e` quietly runs one kind.

**An op handler never sees a run's charms.** The resolver calls each op handler once with
a null `Target` and caches what it returns (`internal/spell/resolve.go:111-115`). The
runner then applies the active charms' patches (`internal/interp/bindings/command.go:422`)
and appends the caller's arguments (`internal/interp/bindings/command.go:127`). A spell
cannot build a joined flag from the active set, so the join has to happen in the runner,
after both.

**The paid targets keep their tags in the magusfile.** `agent-harness-test` runs
`-tags e2e -run ^TestHosts$` (`magusfile.buzz:3621-3624`) and is `needs_approval`
(`magusfile.buzz:234-237`). `retrieval-eval-test` runs `-tags retrievaleval`
(`magusfile.buzz:3575-3583`). Neither is in `ci`. Every file in `internal/agent/harness`
is behind `//go:build e2e` (**read**, `git grep '^//go:build'`). Its tests skip a host
that is not signed in (`internal/agent/harness/host_test.go:314`) and run one that is.

**Benchmarks are already a target.** `magus describe target bench` resolves `bench` in 27
projects (**ran**).

**Only `ci` is a required target name.** test, lint and the rest are recommended. The
record has to hold for a workspace that names its test target otherwise, and for one
whose language is not Go. The first such workspace is expected to be Python. On main its
spell's `pytest` op carries only `debug` (`libs/spell/python/spell.buzz:139-143`).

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
  cache, are needs-approval or uncached, and run on a person's say.

### 2. Why kinds replace a tier by need

`types/charm.go:60-62` rejected kinds because "the same tier would need several charms".
The maintainer finds `extended` vague and wants kinds that compose. Composition is what
removes the cost that objection named. If `integration` and `e2e` stack, a run that wants
both says `test:integration,e2e`, and nobody needs a third charm for their union.
`extended` names neither what a test is nor what it needs. It names "more than the
default", which every new heavy test joins without saying why.

Two rules hold for the kinds:

- A test a kind selects fails on a missing tool rather than skipping. This is
  `extended`'s first rule (`docs/concepts/charms.md:167-169`), kept unchanged. Asking for
  `integration` asked for the cgo and shell completion tests.
- `e2e` runs only where asked. It replaces `extended`'s second rule, that a paid test is
  never behind a charm (`docs/concepts/charms.md:170-172`). The paid agent harness stays
  behind the `e2e` build tag and runs when someone asks for the `e2e` charm, and never by
  default.

### 3. When each runs

| run                                    | default suite | `integration` | `e2e`    |
| -------------------------------------- | ------------- | ------------- | -------- |
| `magus run test` on a person's machine | yes           | no            | no       |
| pull request CI                        | yes           | yes           | no       |
| a workflow or a person that asks       | yes           | if asked      | if asked |

The pull request workflow asks for the charm on `ci`. Today it runs
`magus affected ci:gha --plan` (`.github/workflows/ci.yaml:207`), and it becomes
`ci:gha,integration`. Neither kind goes in `default_charms`. A workflow asks for it by name.

### 4. The spell owns the meaning; the runner joins the flag

A magusfile reads no test kind. Each spell's test op declares two things: a static charm
per kind, and the flags its tool keeps only the last of.

- `joins` maps each such flag to the separator that joins its values. `groups` names the
  `joins` flags whose values are expressions, so each value is parenthesized when two or
  more join (`spells/op.go:189-195` at `8bb6faec7`).
- The runner applies `joins` after the charm patches and the caller's arguments.
  `spell.JoinFlags` replaces the plain append at `internal/interp/bindings/command.go:127`
  (`libs/spell/patch.go:83-127`; read at `8bb6faec7` as `internal/spell/patch.go:68-126`). It folds every occurrence into the
  first one's position and spelling, keeps the order and drops repeats.

| spell op                                                            | `integration`                | `e2e`                | join                                         |
| ------------------------------------------------------------------- | ---------------------------- | -------------------- | -------------------------------------------- |
| `go:go-test`                                                        | `-tags integration`          | `-tags e2e`          | `joins = {"-tags": ","}`                     |
| `python:pytest`                                                     | drops `-m "not integration"` | drops `-m "not e2e"` | `joins = {"-m": " and "}`, `groups = ["-m"]` |
| `rust:cargo-test`                                                   | not decided                  | not decided          | not decided                                  |
| `typescript:node-test`, `typescript:vitest`, `buzz:magus-buzz-test` | not decided                  | not decided          | not decided                                  |

Go (`libs/spell/golang/spell.buzz:293-303` at `8bb6faec7`): `test:integration,e2e` reaches go
as one `-tags e2e,integration`, and a caller's `-tags liblzma,libzstd`
(`magusfile.buzz:3596`) joins the same list.

Pytest selects by marker the other way round. A plain `pytest` runs marked tests too, so
the op's default deselects each kind: `-m "not integration" -m "not e2e"`, joined to
`(not integration) and (not e2e)`. Each kind's charm removes its pair
(`libs/spell/python/spell.buzz:139-155` at `8bb6faec7`). With both active, no `-m` remains.

The name is `e2e`. The name normalizer no longer splits a letter from a digit, so `e2e` is
its own canonical form (pull request 1047). Before that change, 1048's constant reads
`e-2-e` (`types/charm.go:63` at `8bb6faec7`).

### 5. `extended` is retired

`integration` takes over what `extended` selects: `compress_cgo_test` and
`completion_test`. The PR and queue runners provide the codec libraries, Bash and
PowerShell. The completion scripts run directly inside the gate sandbox so candidate
code needs no host Docker socket. `integration` and `e2e` take `extended`'s
place in `reservedCharms`, so their names mean one thing in every workspace.

### 6. Pull request 1043 under this record

| part of 1043                                                      | under this record                                                       |
| ----------------------------------------------------------------- | ----------------------------------------------------------------------- |
| the `integration` build tag and `*_integration_test.go` files     | stands                                                                  |
| the `testpairing` pairing for tagged test files                   | stands                                                                  |
| `TestIntegration*` names and the `-run ^TestIntegration` filter   | changes: the tag selects; the name filter goes                          |
| a separate `integration-test` target that `ci` needs              | changes: `test:integration`; `ci` drops the need, and the workflow asks |
| `INTEGRATION_TAG` and the `go list` package diff in the magusfile | changes: the go spell owns the tag                                      |

### 7. Migration

Pull request 1048 implements the spell, runner and workspace changes together:

1. The spell runner and command bindings gained the `joins` and `groups` fields and
   `spell.JoinFlags`.
2. `libs/spell/golang/spell.buzz` and `libs/spell/python/spell.buzz`: the two charms and their
   `joins`, with spell tests.
3. `types/charm.go`: `integration` and `e2e` are reserved and described.
4. `types/charm.go`: `CharmExtended` goes.
5. `magusfile.buzz`: `test` needs `compress_cgo_test` and `completion_test` under
   `integration`. 1043's `integration-test` target and its `ci` needs go.
6. `.github/workflows/ci.yaml`: `ci:gha,integration`, on a runner with cgo libraries and
   Bash and PowerShell. `.github/workflows/audit.yaml`: the `extended` job goes. `release.yaml`: the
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

| item                                                                     | enforcement                                                              | State               |
| ------------------------------------------------------------------------ | ------------------------------------------------------------------------ | ------------------- |
| the `integration` build tag on Go integration tests                      | 1043's tagged files and its `testpairing` check                          | in progress (#1043) |
| `joins` and `groups` on a Command, applied by the runner after both args | `internal/spell/builtins_test.go`                                        | in progress (#1048) |
| `go-test` and `pytest` declare `integration`, `e2e` and their joins      | `libs/spell/golang/spell_test.buzz`, `libs/spell/python/spell_test.buzz` | in progress (#1048) |
| `integration` and `e2e` reserved                                         | `types/charm_test.go`                                                    | in progress (#1048) |
| `e2e` is its own canonical name                                          | the normalizer tests                                                     | in progress (#1047) |
| `extended` removed                                                       | `types/charm_test.go`                                                    | in progress (#1048) |
| `test` needs the codec and shell tests under `integration`               | `magus describe target test:integration`                                 | in progress (#1048) |
| the pull request workflow runs `ci:gha,integration`                      | `.github/workflows/ci.yaml`                                              | in progress (#1048) |
| `bench` is a target                                                      | `magus describe target bench`                                            | done                |
| the break is recorded                                                    | the `changes/unreleased/` note                                           | in progress (#1048) |

### Principles checked

- [Behavior is code, facts are data](../design/principles/behavior-is-code-facts-are-data.md):
  a kind's meaning lives in the spell, and a magusfile names only the kind. `joins` is a
  fact about the tool, and the runner holds the one algorithm that applies it.
- [Told, never guessed](../design/judgment/told-never-guessed.md): CI runs integration
  tests because the workflow asks for the charm. Nothing detects a CI runner.
- [Sit next to the tools](../design/principles/sit-next-to-the-tools.md): the run shows
  one plain `-tags a,b` or `-m` expression a person can paste into go or pytest.
- [magus is its own first consumer](../design/principles/magus-is-its-own-first-consumer.md):
  this repository asks for `integration` the way a Python workspace does.
- [Delete before you add](../design/principles/delete-before-you-add.md) and
  [Break now, hold still later](../design/principles/break-now-hold-still-later.md):
  `extended` goes with no alias.
- [A deliberate break never merges red](../design/principles/a-deliberate-break-never-merges-red.md):
  the break lands with its changelog line and the workflow change in one pull request.
- [No silent defaults](../design/judgment/no-silent-defaults.md): a kind that was asked for
  fails on a missing tool. Today's silent loss of one `-tags` is the default the join
  removes.
- [Human in the loop](../design/principles/human-in-the-loop.md): strained. The paid
  harness runs under `test:e2e` on a signed-in machine, and anyone who can type a charm
  can ask for it. The maintainer ruled that `e2e` runs only where asked, and
  `agent-harness-test` stays a `needs_approval` target.
- [Built for the largest monorepos](../design/principles/built-for-the-largest-monorepos.md):
  strained. 1043 made integration tests a target so the planner could give them a shard.
  As a charm they run inside `test`'s step.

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

**Static per-charm patches with no join.** It is the least code. It lost because go keeps
only the last `-tags` (Context, **ran**), and nothing warns. Reopen only if go starts
merging repeated `-tags`.

**The spell builds the joined flag from the active charms.** It keeps the join in Buzz. It
cannot run: the handler is called once with a null `Target` and its answer is cached
(`internal/spell/resolve.go:111-115`). Reopen if op handlers are ever called per run.

**A build tag of its own for the paid harness.** It keeps paid tests out of `test:e2e`. The
maintainer ruled against it: the harness stays behind `e2e`, and `e2e` runs only where
asked.

**`integration` in `default_charms` locally.** It lost to the maintainer's pick: the local
default stays the suite every change pays for.

## Consequences

Every pull request pays for the codec and completion tests that ran weekly until now. The
runner needs a C toolchain with liblzma and libzstd, Bash, and PowerShell.

A workspace gets kinds that mean the same thing in Go and Python, under whatever its test
target is called. A spell author who adds a test op owes both mappings, and a `joins`
entry for any flag the tool keeps only the last of.

`test:e2e` on a signed-in machine runs the paid harness tests and spends tokens.

`integration` no longer has its own shard, timeout and memory. They are `test`'s.

## Open questions

- How `cargo-test`, `node-test`, `vitest` and `magus-buzz-test` map the two kinds. Not
  read. Whether cargo merges repeated `--features` is not checked.
- Whether pytest keeps only the last `-m` is 1048's premise. It matches argparse's
  default `store` action and was not run here. Whether a `-m` naming an unregistered
  marker warns under `--strict-markers` is not checked.
- The cost of `ci:gha,integration` per pull request has not been measured.
  1043's `integration-test` limits (25m,
  10240 MB, 4 slots) are evidence that the work is heavy.
- 1043 names its own shard as the reason it is a target. That is evidence against the
  charm form. The pick stands, and the measurement under Alternatives reopens it.
- An agent told to make the tests pass can reach for `test:e2e` on a signed-in machine
  (`docs/concepts/charms.md:170-172` names that risk for `extended`). The ruling stands.
  No guard rule yet keeps an agent from asking for `e2e`.
