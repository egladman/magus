---
title: "ADR 0090: one exact resolver for workspace names"
order: 90
description: A name the workspace holds (a path, a command, a config key, a symbol, a target) resolves through one exact resolver over the tracked tree and the graph. The diagram, the docs dead-reference lint and the dead-code tooling stop keeping their own copies, modeled on how Go splits x/mod primitives, x/tools frameworks and cmd/go's private model. Fuzzy matching stays for did-you-mean messages and never answers a citation.
tags: [adr, decision, names, graph, docs, lint, diagram, clikit]
status: accepted (in progress)
date: 2026-12-23
---

# ADR 0090: one exact resolver for workspace names

## Context

Three checks answer "does this name exist in the workspace" in three ways, and
the dead-code side is the only one already on one code path. Read at `bec7c4f28`,
with base `cf8371bef`, and at `origin/docs-dead-references` (`0be7cec37`, PR #1253),
on 2026-12-23:

- The diagram resolves through the graph. A box takes `magus\graph().dir(path)`,
  which reaches `knowledge.Graph.Dir` (`internal/graph/knowledge/query.go:1057`). A
  path with no dir node fails with `DirNotInGraph`. A symbol anchor takes
  `magus\graph().refs(symbol)`, the only resolver that tells an absent name from an
  unknown one.
- The docs adapter in PR #1253 (`internal/graph/knowledge/docs.go`) does not use the
  graph. It checks paths with `os.Stat` and `TreeWalk.dropIgnored`, walks the command
  tree itself, and walks `config.Config` with reflection. It never checks symbols:
  `symbolSuffixRe` cuts `internal/hint.Nearestt` down to `internal/hint`, so a doc
  naming a deleted function passes while the package exists. The diagram refuses the
  same citation.
- Dead code goes through one function, `knowledge.Graph.Unreferenced`
  (`unreferenced.go:39`), a reverse traversal over inbound `calls` and `references`
  edges. It ignores `depicts` and `documents`, so a deletion candidate never says that
  a doc page or a diagram still names it.

The duplication is wider than three checks. Levenshtein distance is written six
times. Read at `f8b0f1adc` on 2026-12-24:

| file                                 | function       | counts                     |
| ------------------------------------ | -------------- | -------------------------- |
| `internal/hint/nearest.go`           | `Distance`     | runes                      |
| `internal/guard/builtin/builtin.go`  | `distance`     | runes                      |
| `internal/edit/change.go`            | `distance`     | bytes, banded by a `limit` |
| `libs/clikit/command/command.go`     | `editDistance` | bytes                      |
| `libs/gopherbuzz/checker_members.go` | `editDistance` | bytes                      |
| `conventions.go`                     | `editDistance` | bytes                      |

Four of the five copies beside `hint.Distance` count bytes, so the same typo gets
different candidates depending on which door it reaches. Two docs checks for inline
paths run side by side: the older `docs/lib/conventions.buzz` `pathReferences` against
disk, and #1253's adapter against the tree walk. Their shape rules differ.

Command words had a third walk. magus's own dispatch, `cmd/magus/subcommands.go`
`dispatchSub`, is a `switch` with its own unknown-word branch, not clikit's `Invoke`,
and the guard read a closed group out of a `Usage` `<a|b>` alternation with a regex. PR #1259 (`987ec6ed2`) moved both onto `command.Resolve`; D3 records it.

Two facts found while mapping set the constraints:

- **The graph's node set is not the tracked tree.** `magus explain .github/workflows/ci.yaml`
  answers "no node matches". `magus explain magus.yaml` fuzzily resolves to
  `doc:changes/unreleased/self-reads-no-magus-yaml.md`. A resolver that checks paths
  against graph nodes calls real files dead, and a resolver that falls back to fuzzy
  matching calls dead names alive. A citation resolver has to be exact, over the tracked
  tree.
- **The `depicts` edge dangles silently.** `knowledge/diagrams.go:diagramCalls` writes a
  `depicts` edge to `dir:<p>` without checking that the node exists. The diagram refuses
  at draw time; the graph does not record it.

[ADR 0076](0076-a-library-under-libs-is-a-nested-module-that-imports-nothing-of-magus-outside-libs.md)
bars a library under `libs/` from importing the graph. So a resolver that reads the graph
cannot live in `libs/`, and only the magus-agnostic primitives can.

The Go team splits this kind of tooling in three. `golang.org/x/mod` holds small
primitives that `cmd/go`, gopls and pkgsite all call, so none of them disagrees on what a
valid module path is. `golang.org/x/tools` holds frameworks and doors. `cmd/go`'s
`internal/load` keeps the authoritative model private, and `go/packages` reaches it
through a door (`go list -json`) rather than by importing it.

## Decision

The person accepted the recommendation on each of D1 to D11 on 2026-12-23. A name the
workspace holds resolves through one exact resolver. The job rows that build each part
are named in the table, with its State.

### Where the code lives (D1 to D4)

- **D1. The graph resolver is `Graph.Cite` in `internal/graph/knowledge`.** Its doors are
  `magus\graph()` for Buzz, the root SDK, and graph attributes and edges for lints. The
  `libs/` modules get only the primitives in D2 and D3. `Cite` answers a named three-state
  verdict, `present`, `absent` or `unknown`, with the evidence that decided it: the tracked
  path, the command chain, the config key or the symbol's definition. It never answers
  `(bool, error)`, and `unknown` is a verdict, not an error. Job `shared-refs/graph-cite`.
- **D2. The did-you-mean primitive is `libs/text/nearest`,** in the existing generic
  module `libs/text`. It is the body of `internal/hint/nearest.go`, working on runes and
  case-folded, with the shared threshold. Its callers are the five copies in the table
  above, including `libs/gopherbuzz/checker_members.go`, which moves with them. Job
  `shared-refs/nearest`.
- **D3. Command resolution is `libs/clikit/command.Resolve`.** A closed group is declared
  on `Command` by the `Closed` field, and the usage regex is deleted. `dispatchSub` and the
  guard's `walkArgv` (`internal/guard/unknown_argv.go`) call it, and `commands.Root` is
  declared `Closed`. The docs adapter reaches it through `Cite` (D7). Built by #1259.
- **D4. Config keys are looked up in the generated `ConfigurationSpec`,** in
  `internal/config/gen/settings`. The reflection walk in the docs adapter is deleted.
  Job `shared-refs/config-key-lookup`.

### What a name is checked against (D5, D6)

- **D5. A path is checked against the tracked set:** the files the VCS tracks in the
  checkout's index (`git ls-files` in git), and the directories that hold them. An
  untracked file does not count, ignored or not, because a fresh checkout lacks it. The
  set is persisted once in the graph and read by every caller: docs, links and `Cite`.
  Disk is not used, because it passes build output that a fresh checkout lacks. Graph file
  and dir nodes are not used either, because `.github/workflows/ci.yaml` has none.
- **D6. Docs claims resolve in a pass after assembly.** The docs adapter extracts while it
  builds; the pass resolves each claim through `Graph.Cite`. A present claim becomes a
  `documents` edge, so the dead-code side can read it (D9). Job `shared-refs/graph-cite`.

### Commands, lints and dead code (D7 to D10)

- **D7. No new node kind for commands.** `Cite(command)` delegates to `command.Resolve`,
  since the command tree already sits in the binary. Job `shared-refs/graph-cite`.
- **D8. The Buzz conventions path check in `docs/lib/conventions.buzz` is deleted,** after
  one measured run that compares its findings with the graph pass on the current tree,
  with `README.md` and `CONTRIBUTING.md` added to the docs lint's scope. The lint pair
  `prose-names-targets-that-exist` and `prose-names-things-that-exist` folds into one.
  Jobs `shared-refs/lints-fold` and `shared-refs/conventions-paths-delete`.
- **D9. Deletion candidates list `cited_by`** (docs and diagrams) and refuse nothing. A
  candidate that a doc cites is shown with the citation, not hidden. This is a measure,
  not a verdict. Job `shared-refs/candidates-cited-by`.
- **D10. A doc naming `pkg/dir.Symbol` resolves the symbol,** and answers `unknown` when no
  index covers the file. The diagram already holds a symbol to this standard. Job
  `shared-refs/graph-cite`.

### The record (D11)

- **D11. This ADR and a refusals row record the ruling.** The row refuses fuzzy resolution
  of a citation; see [the refusals record](../design/refusals.md).

### Parts and state

| part | decision                                                                   | job                                                              | State       |
| ---- | -------------------------------------------------------------------------- | ---------------------------------------------------------------- | ----------- |
| D1   | `Graph.Cite` in `internal/graph/knowledge`, a three-state verdict          | `shared-refs/graph-cite`                                         | in progress |
| D2   | `libs/text/nearest`, gopherbuzz included                                   | `shared-refs/nearest`                                            | planned     |
| D3   | `command.Resolve`, closed groups declared on `Command`                     | #1259                                                            | done        |
| D4   | config keys from `ConfigurationSpec`                                       | `shared-refs/config-key-lookup`                                  | planned     |
| D5   | the tracked set, persisted in the graph                                    | `shared-refs/graph-cite`                                         | planned     |
| D6   | docs claims resolve in a pass after assembly                               | `shared-refs/graph-cite`                                         | in progress |
| D7   | `Cite(command)` delegates to `command.Resolve`; no command nodes           | `shared-refs/graph-cite`                                         | planned     |
| D8   | `conventions.buzz` path check deleted after a parity run; lint pair folded | `shared-refs/conventions-paths-delete`, `shared-refs/lints-fold` | planned     |
| D9   | deletion candidates show `cited_by`, refuse nothing                        | `shared-refs/candidates-cited-by`                                | planned     |
| D10  | `pkg/dir.Symbol` resolves to the symbol; `unknown` without an index        | `shared-refs/graph-cite`                                         | done        |
| D11  | this ADR and a refusals row against fuzzy citation matching                | `shared-refs/adr`                                                | done        |

What is built and what `in progress` leaves out, read on 2026-12-26:

- **D1.** `Graph.Cite` judges a path and a path-qualified symbol. It has no command kind
  (D7) and no config-key kind (D4), and no Buzz or SDK door. A name that picks several
  symbols is `unknown` with the candidates, so the verdict stays three-state.
- **D5.** The tracked set is not persisted. A path claim is judged while the docs shard
  builds, against the walk's files that the VCS does not ignore, and `Cite` on a stored
  graph answers `unknown` for a path with no node. A node per tracked path was measured
  and left out: 10,410 tracked files against 23,393 nodes in the default graph.
- **D6.** Path and symbol claims resolve after extraction. A held path becomes a
  `documents` edge from its section in the links shard. A symbol claim waits on its
  section as a `claim.N` attr, since a domain build holds no symbol index, and is judged
  wherever symbol shards merge. Commands and config keys still resolve inside the adapter.
- **D10.** After a directory only a capitalized name is read as a symbol, the rule the
  adapter already had. After a file any dotted identifiers are, so a language with
  lowercase names is cited through its file.

### Principles checked

- [One source, every door](../design/principles/one-source-every-door.md): the capability
  lives once in the layer every caller reaches. The CLI, Buzz, MCP and the SDK are doors
  onto `Graph.Cite` and `command.Resolve`. The current duplication breaks this rule, and
  the decision removes it.
- [Measures in, verdicts out](../design/principles/measures-in-verdicts-out.md): the
  resolver measures present, absent or unknown, and `hack/lint` decides. D9 and D10 follow
  it: candidates carry `cited_by` as a measure, and an index that does not cover a file
  gives `unknown`, which no lint may read as a pass or a failure.
- [A copy can be the right answer](../design/principles/a-copy-can-be-the-right-answer.md):
  the copies merge because their semantics, knobs and bugs are shared. The rune and byte
  disagreement in D2 is the bug the principle warns about. The docs path check in D8 is
  deleted for the same reason.
- [Abstract at the right layer](../design/principles/abstract-at-the-right-layer.md): D1
  rejects an interface package under `libs/magus/resolve` whose only implementation sits
  in `internal/`.
- [Delete before you add](../design/principles/delete-before-you-add.md): D2, D3, D4 and D8
  each remove a walk, a regex or a copy before the shared one is used.
- [ADR 0076](0076-a-library-under-libs-is-a-nested-module-that-imports-nothing-of-magus-outside-libs.md):
  D1 places the graph resolver outside `libs/`, and only the primitives go in.
- [A deliberate break never merges red](../design/principles/a-deliberate-break-never-merges-red.md):
  D3's `Closed` field breaks no clikit caller, since a keyed literal compiles without it.
  The behavior changes in two places. A `Closed` command with a `Run` refuses a word that
  names no child, where it used to take it as an operand. magus's guard no longer reads a
  `Usage` alternation to decide anything. Both merged green in #1259, with no shim.

## Alternatives

### D1: where the graph resolver lives

- **B. `libs/magus/resolve`, an interface module with the graph behind it in `internal/`.**
  Rejected: one implementation sits behind the seam, which
  [abstract at the right layer](../design/principles/abstract-at-the-right-layer.md) argues
  against. Reopen when a second implementation outside `internal/` needs the same contract.
- **C. Push the graph model into `libs/magus/graph`.** Rejected for this change: a large
  migration, out of scope, and the model stays private as Go's `cmd/go/internal` does. Reopen
  as its own decision once a non-magus caller needs the model itself.

### D2: home of the did-you-mean primitive

- **B. A new module, `libs/nearest`.** Rejected: a module for one function, when `libs/text`
  already holds the generic text helpers.
- **C. Keep the copies, each with one line saying why.** Rejected: the copies already
  disagree. Four of five count bytes where `hint.Distance` counts runes, so one typo gets
  different candidates by door. Reopen only with a typo set where the byte and rune answers
  match on every input.

### D3: command resolution

- **B. The same `Resolve`, with the usage regex kept inside clikit.** Rejected: it parses
  help text where a declaration can carry the closed group. Reopen if a group cannot be
  declared on `Command` without changing a command's behavior.
- **C. Leave the dispatch, guard and docs walks as copies.** Rejected: dispatch, the guard
  and the docs adapter must see every command added to the tree, which is the case a copy
  fails. Reopen if the guard's flag handling cannot share the walk.

### D4: config keys

- **B. Share `clikit/generate/fromstruct`'s walker at runtime.** Rejected: the generator
  already walks the struct, so the walk belongs at generate time and the lookup reads its
  output.
- **C. Keep the docs reflection.** Rejected: it is a second inventory of `config.Config`.
  Reopen if the generated spec drifts from the struct in a way the generator cannot see.

### D5: what a path is checked against

- **B. Graph file and dir nodes.** Rejected on measurement: `.github/workflows/ci.yaml` has no
  node, and `magus explain .github/actions` fuzzily resolves to an import node. Reopen if the
  graph's node set comes to cover the tracked tree.
- **C. Disk, with `os.Stat`.** Rejected: `docs/lib/conventions.buzz` `pathReferences` and
  #1253's docs adapter check disk today, and disk passes build output that a fresh checkout
  lacks. Reopen if a citation has to name a build output, which would make that output a
  workspace name; none does today.

### D6: when docs claims resolve

- **B. Keep resolving inside the adapter, against the tree walk and the command tree.**
  Rejected: that is the second resolver this ADR removes, and the dead-code side cannot read
  a claim the adapter never stores. Reopen if the pass costs more than the adapter in a
  measured build.

### D7: commands in the graph

- **B. `command` nodes from `commands.Root`, so `explain "job exec"` works.** Rejected for
  now: it adds a node kind to build and persist, and the tree is already in the binary. Reopen
  when a person asks `explain` for a command and the answer is missing.

### D8: the Buzz conventions path check

- **B. Keep it as a second check.** Rejected: two checks answer one question with two shape
  rules, and the docs lint then disagrees with itself.
- **C. Port it to a new `magus\graph().cite` door.** Rejected: the door would carry a second
  copy of the logic the graph pass already holds. Reopen if the parity run shows findings the
  graph pass cannot express.

### D9: deletion candidates and dead prose

- **B. Hide a candidate that a doc cites.** Rejected: a verdict made from a citation hides a
  candidate that may be dead, and the citation may be the stale half. Reopen with a measured
  case where showing the citation did not stop a deletion.
- **C. Neither.** Rejected: the dead-code side then never says a doc still names a deleted
  function, which is the gap the research found.

### D10: a doc naming `pkg/dir.Symbol`

- **B. Check the dir only, as #1253 does today.** Rejected: a doc naming a deleted function
  passes while its package exists. Reopen if a measured docs build shows symbol resolution
  costing more than the rest of the docs lint.

### D11: where the ruling is recorded

- **B. An amendment on ADR 0076 only.** Rejected: 0076 covers where libraries may import, not
  how names resolve. The ruling needs its own record, and the refusal row needs a page to
  cite.

## Consequences

- A clikit `Command` declared `Closed` refuses a word that names no child, through
  `Resolve` and through `Invoke` even when it has a `Run`. No caller breaks at compile;
  the change is behavioral and opt-in per command. magus's guard reads the declaration
  and no longer reads `Usage`.
- The tracked set is persisted once in the graph, adding one shard to the graph build. The
  size is open; see below. A doc citing a new file fails until the file is tracked.
- The docs lint's verdicts change. The D8 parity run must record the findings before and
  after on the current tree, so a new finding is either a real dead name or a rule to fix.
- D2 moves code from `internal/hint` into `libs/text`, and D5 changes the graph build, so
  the integrator runs `magus affected ci` once after both, as the exception for moved
  packages allows.
- A doc may cite a symbol the index does not cover. D10 answers `unknown` there, so the
  citation stays unchecked until the index covers the file.
- Fuzzy matching stays where it already does its job: the did-you-mean line in an error
  message, after an exact miss. It answers no citation. See the refusals row.

## Open questions

- **The parity run (D8).** What the `conventions.buzz` path check reports that the graph pass
  does not, on the current tree, is not measured yet. Job `shared-refs/conventions-paths-delete`
  records it before the deletion lands.
- **The persisted path set's size (D5).** The docs candidate set is the one measure so far.
  A shard is sized before it is built.
- **The banded copy (D2).** `internal/edit/change.go`'s `distance` takes a `limit` and
  computes only the band under it, a knob the other copies lack. Job `shared-refs/nearest`
  either gives `libs/text/nearest` the limit or keeps the copy with one line saying why.
- **The `magus.yaml` answer.** `magus explain magus.yaml` fuzzily resolves to an unrelated
  doc because a bare `name.ext` has no `/`, so `pathShaped`
  (`internal/graph/knowledge/query.go`) sends it to fuzzy matching. Job
  `shared-refs/graph-cite` fixes it: `explain` resolves a path-shaped name through `Cite`
  before any fuzzy match.
- **Command nodes (D7).** Whether `explain` should answer for a command stays open until a
  person asks for it.
