---
title: A change answers only for what it did
order: 47
description: A check reads the whole project and says the same thing about the same tree; a change is charged with what it brought or made worse, and what counts as old is a row in the tree or the base the check names.
tags: [design, principle, gates, debt, linters]
---

# A change answers only for what it did

"What does this check judge" is two questions, and they have different answers.

What a check reads is the whole project. A check that reads only the lines a
change edited misses what the change broke somewhere else: the function it
orphaned, the switch that now lacks a member. It also gives one tree two answers,
one per diff. So a check measures everything it owns, and the same tree gives the
same findings.

Whom a finding is charged to is the change that brought it or made it worse. A
person who edits one function did not write the 182 names that predate a naming
rule, and did not publish the advisory that arrived overnight. Charge them anyway
and the check gets muted, or the change grows a refactor nobody asked for. An agent
handed findings it did not cause does the second every time.

Touch charging is banned. A rule may not charge a change for a finding in code the
change edited but did not make worse, whatever the rule's tier. Editing a line
inside an old function does not make the function's old shape the change's.

Both answers hold once what counts as old is written down. It has two homes, and a
check uses one of them.

- A named item goes in the project's `analyzers.yaml`. `baseline` lists the debt
  the rule arrived with and only shrinks. `exits` lists decisions, each with a
  reason. The verdict then reads one tree, so it is the same in every checkout,
  with no history and no network.
- A magnitude or a comparison is read against the base revision. A function may
  not score worse than it did, a file may not hold more violations, an API may not
  differ. A number typed into a file goes stale the first time two fixes merge, so
  the base's own measure is the record. A verdict that reads the base names the
  base it read. With no base it says it could not judge; it never treats everything
  as new, or nothing.

A row that goes stale keeps failing the change that made it stale, so the author
who made it stale removes it. A row that goes stale only in the merged candidate,
because two changes that each passed fixed the same debt, is pruned there by the
merge queue, and no author is charged for it.

Advice follows the same rule more strictly, because nobody signs for advice. It is
shown only for what the change brought. The backlog is a query a person runs with
`magus doctor` at the keyboard. No lint run and no flag prints it.

Main answers for everything. A finding no change can be charged with, because the
world moved under an unchanged tree, fails main and its schedule. The merge queue
judges the merged tree before it becomes main, so two changes that pass apart and
fail together stop there and reach no later author.

The person who adds a rule, or tightens one, pays its full cost in the same change.
The cost is either the sweep, which fixes every finding before the rule takes
effect, or the named baseline rows the author writes. A later editor is never
charged for those old findings. A baseline row is debt with a deadline: a release
does not ship while one remains, so the author must clear the debt or name a reason
in `exits`.

Skipping a project a change cannot reach is not a narrower judgment. Its inputs did
not move, so its verdict is the one it already had.

A baseline that fixes keep colliding in, or a base-read verdict that differs
between a pull request and its queue candidate often enough to cost reruns, reopens
which home a check uses.

## Enforced by

- A baseline only falls. `libs/analyzer/policy.buzz` fails a finding no row names
  and a row that absorbs less than it allows. A project with no `analyzers.yaml`
  has no baseline and no exits.
- A job's write paths never list `analyzers.yaml`, so the guard denies an agent's
  edit to it.
- `magusfiles/quality/conformance-ceiling.buzz` fails a touched file that holds
  more violations of a held metric than it held at base, and an item past its
  anchor that grew. A violation follows its declaration, so a move counts on
  neither side.
- `hack/lint/touched-functions-keep-change-risk-under-10.buzz` charges a touched
  function only when it is past 10 and worse than itself at base
  ([ADR 0023](../../decisions/0023-touched-functions-meet-change-risk-and-their-mutants.md)).
- `hack/ci/modules/deviations.buzz` counts only a ledger line the change added,
  and with no base it is an error naming the base
  ([ADR 0021](../../decisions/0021-a-change-accepts-the-findings-it-causes.md)).
- `magusfiles/quality/advisories.buzz` marks each finding introduced, inherited or
  unknown against the base. Inherited is printed on a change and fails main and a
  queue candidate (`--inherited=fatal`).
- `keepAdded` in `.github/actions/advice/conformance.buzz` keeps a finding only for
  a name the pull request added.
- The merge queue kicks an author back only for what their own change did
  ([Merge queue](../../concepts/merge-queue.md)).

Not enforced yet, and so a debt in [Where this is strained](../strained.md):

- The analyzer runner prints every judgment finding in the tree on every run, and
  the conformance rule prints every advice-metric violation. Advice is not yet
  shown only for what the change brought.
- Touch charging is still live. The four Go analyzers `inlineliteral`, `passthrough`,
  `jsonlstate` and the blank-error one charge a function because a change touched
  it, and read their base from `.golangci.yml` instead of from magus.
- Nothing makes a check declare that its verdict reads the base.
- No base means five different things across five checks.
- Counts are still typed into `analyzers.yaml`.
- `magus doctor` does not yet list the baseline rows left per rule, and a release
  does not yet refuse while a baseline row remains.
- The merge queue does not yet prune a row that goes stale only in its merged
  candidate.

## Good

```yaml
namewords:
  baseline:
    internal/jobs/feed.go: [CursorAt, countAt]
```

`CursorAt` was there when the rule arrived, and it is listed. A new `entryAt` in
that file fails in any checkout, with no base read.

```text
parse.Parse has change risk 42.00 (complexity 6, coverage 0%), past 10 (12.00 at base)
```

The function was already past 10. The change is charged because it made it worse,
and the line shows both numbers.

## Bad

```yaml
issues:
  new-from-rev: origin/main
```

The check is green because it stopped reading old lines. Nothing lists what it
skipped, a finding the change causes on a line it did not edit never prints, and
the same tree passes or fails with the clone's `origin/main`.

```text
This adds a target whose name differs from what the rest of the workspace calls the same work.
```

That heading sat over `compress-cgo-test` on pull requests 120 to 125, none of
which touched the target. It was charged to whoever reached its project.

```text
inlineliteral: feedPage passes a literal to newCursor, a call its author did not write
```

A one-line edit went inside `feedPage`, and the analyzer reported a literal in a
call the edit did not write. The edit did not make that call worse. Charging the
change for the function's old shape is touch charging.

## See also

- [Move fast, but leave nothing worse where it costs](move-fast-leave-nothing-worse.md)
- [A deliberate break never merges red](a-deliberate-break-never-merges-red.md)
- [Measures in, verdicts out](measures-in-verdicts-out.md)
- [No news is good news](no-news-is-good-news.md)
- [No silent defaults](../judgment/no-silent-defaults.md)
- [How the linters work](../../concepts/linters.md)
- [Pull request advice](../../guides/integrations/pr-advice.md)
