---
title: "ADR 0086: a check that reads host wiring never installs it"
order: 86
description: harness-drift only reads. It has no edge to harness-install and lint does not need it, and under a job lease the install verifies and writes nothing.
tags: [adr, decision, harness, magusfile]
status: draft
date: 2026-12-23
---

# ADR 0086: a check that reads host wiring never installs it

## Context

The host files a harness installs are ignored by git, so a private checkout
holds none. Until 2026-12-09, CI installed them in a wrapper before any target
ran. #1134 deleted the wrapper on the rule that the gate's target installs what
it needs. Shard `1b .` then failed `harness-drift` in CI run 48376879817, and
commit `594b6e6af` gave the check an edge to a new `harness-install` target 44
minutes later. No note records another reason.

An earlier form of the same edge, to `go-build` (#1011), had been removed by
pull request #1097 on 2026-12-05. A leased worker could not reach a passing `lint`, and the
person ran it by hand in three checkouts.

With the edge, the check could not do its job. Unleased, the install wrote every
file the check then read. Under a lease, the install refused and the check never
ran: on 2026-12-23 it failed that way with all five harnesses reported current
(`out2f688d4a08a8`).

MGS4008 refuses a writer and a reader in one `ctx.needs` call with no order
between them. `lint` named `harness-drift` in the same call as `conventions`,
which installs.

## Decision

| item                                                                                                            | State        |
| --------------------------------------------------------------------------------------------------------------- | ------------ |
| Under a job lease, `magus agent harness install` writes nothing and fails naming each path it would change.     | done         |
| `harness-drift` has no dependency and only reads. It fails in a checkout with no installation.                  | done         |
| `lint` does not need `harness-drift`. `conventions` and `conventions-test` still reach `harness-install`.       | done         |
| A target that needs host files in a clean checkout needs `harness-install` itself.                              | done (#1134) |
| Repair of a checkout with no installation stays on `go-build` and the `checkout.fallback` line in `magus.yaml`. | done         |

### Principles checked

- [The host wiring is yours](../design/judgment/the-host-wiring-is-yours.md) separates installing the wiring from reporting drift, and this keeps them separate acts.
- [Human in the loop](../design/principles/human-in-the-loop.md) puts a point only where the person's judgment changes the outcome, so a read-only check asks nobody.
- [No silent defaults](../design/judgment/no-silent-defaults.md) rules out a drift check that repairs first and then answers "current".
- [Friction that carries meaning](../design/principles/friction-that-carries-meaning.md) rules out a refusal that told every caller the same sentence.

## Alternatives

**Keep the edge.** The check could not fail unleased and could not run leased
(`out2f688d4a08a8`). Revisit if a harness's install converges only on a second
run and only drift after install would show it.

**Delete the edge and leave `lint` as it was.** MGS4008 would refuse `lint`, and
`harness-drift` would fail in a private checkout, as in #1011 and run
48376879817. Revisit if the host files become tracked.

**Keep drift in `lint` and order the install before it there.** `lint` would
read an answer the install had already given. Revisit with a run where `lint`
passed over an installation the install left wrong.

**Put the install back as a CI step.** #1134 removed `--setup` on purpose, and
the queue makes its checkout inside the command. Revisit if `queue gate` regains
a setup step.

**Pass `harness-drift` when no installation exists.** An absent installation
that answers "current" is a silent default. No reason to revisit is known.

## Consequences

A worker's `lint` passes over a current installation and names the stale paths
otherwise. `lint` no longer reports drift on its own: for a harness not guarded
by hooks, nothing in `lint` reads the plan again after an unleased install.

## Open questions

- Does `lint` need a convergence check for harnesses not guarded by hooks?
- Does `conventions` need host files, or does it only match them through
  `**/*.buzz` and `**/*.yaml`? If only by glob, narrowing its reads would remove
  its edge to the install too.
