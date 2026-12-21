---
title: "ADR 0083: test the behavior at its own boundary"
order: 83
description: Choose the lowest layer that can expose a failure. Extend an existing scenario when it can show the same failure, and use real collaborators for guarantees that depend on them.
tags: [adr, decision, testing]
status: draft
date: 2026-12-20
---

# ADR 0083: test the behavior at its own boundary

## Context

The layout renderer needed `layout\Guides`. The binding generator derived
`magus/layout` from the package path. A new test with an explicit module
could pass while an old test still required that derivation.

On 2026-12-20 at `7ee4939c6`, three cases in the
[configuration suite](https://github.com/egladman/magus/blob/7ee4939c683d71e4c6a39e246c40042582a571de/libs/gopherbuzz/buzzgen/config_test.go)
shared the `namespacedConfig` fixture. They checked an explicit child
namespace, the absence of a top-level default and package or type overrides.
The same fixture expresses both an omitted module and an explicitly empty
one. No renderer has to run to observe the resulting namespace.

The [job store](https://github.com/egladman/magus/blob/7ee4939c683d71e4c6a39e246c40042582a571de/internal/jobs/store_test.go)
shows where reuse stops. `TestStaleBinaryWritesNothing` supplies a version
error and checks the diagnostic and the absence of a file. It starts with
an empty directory. It could pass even if a stale writer damaged an existing
ledger during an upgrade.

## Decision

State the invariant first. Who acts, what triggers the action, and what
result and side effects must an observer see? Include what must stay
unchanged. Find the lowest layer where breaking that promise would fail a
test. Ask which existing case would have to change if the promise changed
again.

### Extend or separate

Read the setup and assertions of that case. When the actor, setup and
point of failure match, keep the expectation there.

- If it already catches the failure, stop.
- For another input to the same rule, add a row. For a missing effect,
  extend the assertion. If the rule changed, replace the obsolete
  expectation and rename the case to say what now holds.
- Give a distinct observable failure, lifecycle or integration boundary
  its own scenario. Name the fault that would leave the existing case
  green. A separate scenario can still share a fixture or live in the
  same file.

For example, keep omitted, empty and explicit modules in the configuration
fixture. `TestAChildPackageUsesItsExplicitNamespace` checks the chosen
name. Whether the generator can reach a referenced type belongs with
reachability tests. A correct name can still refer to a missing type.

### Choose what must be real

For a caller's decision, let a fake collaborator supply the answer.
A caller that receives an incompatible-version error must report it and
abandon the write. A fake can force that branch regardless of which
version the developer has installed.

For the writer's guarantee, use the real store with disposable files.
Have another writer commit an incompatible record while the first waits
for the lock. Release the lock, require the waiting writer to refuse, and
compare the ledger byte for byte with what the other writer left. A fake
that always reports an error would hide a check made before the lock.

For an upgrade across processes, keep an old process alive while replacing
the executable. Restart against the same state and check that the new
process sees the accepted work exactly once. Reopening a store in one
process cannot show which executable ran. The lock and restart scenarios
describe how to test those guarantees. Their results remain open.

### Find a candidate

Use the same [placement lookup](https://github.com/egladman/magus/blob/main/internal/agent/skills/magus-test-design/reference.md#placement-lookup)
for a proposed change and a requested audit. Supply the source, known
suites and proposed test role for a change. Pass `-- dir:<path>` to the
lookup for an audit. It considers direct indexed files in that directory
and recognizes suites by test splits. Check other callers separately.
Use the graph's declared relationships across languages. A filename alone
cannot identify what a test observes.

- A missing, stale or partial index leaves a gap. Record it. An unknown
  pair leaves coverage open even with a current index.
- A test split suggests a suite. A reference through a helper suggests
  indirect reach. Follow the helper to see which result reaches the test.
- A direct reference identifies a candidate even when several suites
  share the same helper. Claim direct coverage only after reading the
  assertion and confirming that the selected run exercised the case.

### Enforcement

| Responsibility                                                                                                                                                                                                                                   | State     |
| ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | --------- |
| Planning and the requested audit share the [embedded placement decision](https://github.com/egladman/magus/blob/main/internal/agent/embed.go). It suggests a candidate or reports an unknown pair.                                               | done      |
| This repository's [Go analyzers](https://github.com/egladman/magus/tree/main/libs/testpairing) check file pairing and package placement.                                                                                                         | done      |
| Reviewers compare the proposed assertion with the closest case and ask which failure would escape it. The [test design skill](https://github.com/egladman/magus/blob/main/internal/agent/skills/magus-test-design/SKILL.md) gives the procedure. | done      |
| Automatic judgment that two scenarios prove the same behavior.                                                                                                                                                                                   | not built |

### Principles checked

- [A copy can be the right answer](../design/principles/a-copy-can-be-the-right-answer.md) keeps independent failures separate even when their setup looks alike.
- [No silent defaults](../design/judgment/no-silent-defaults.md) keeps missing index evidence visible.
- [Enforcement, not pinky promises](../design/principles/enforcement-not-pinky-promises.md) puts mechanical pairing in lint and leaves the meaning of assertions to review.
- [The outer harness stays outside](../design/judgment/the-outer-harness-stays-outside.md) keeps the placement guidance in reviewed files and the recommendation advisory.

## Alternatives

**Require a new test for every fix.** A quota rewards a second layout
fixture while the obsolete expectation survives. Revisit if a class of
regressions needs independent execution that a row in the existing suite
cannot provide.

**Audit every suite on every change.** The directory lookup can miss
external suites and runtime discovery. Repeating it across the tree
would still leave those gaps. Revisit if a measured sample shows missed
failures that a wider lookup reliably identifies at an acceptable cost.

## Consequences

Reviewers can ask for the missing assertion or the distinct failure
without counting tests. An upgrade claim still costs a process test even
when the caller's refusal is well covered. [ADR 0065](0065-a-test-kind-is-a-charm.md)
continues to govern how a run selects tests. The selected kind alone
cannot establish which behavior a case exercises.
