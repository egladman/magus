---
title: magus-architecture-review
generated_from: internal/agent/skills/magus-architecture-review/SKILL.md
description: "Gather architecture evidence from the magus knowledge graph (package imports, layers, symbol callers, churn, ownership) instead of reading files."
tags: [agents, skills, magus-architecture-review]
---

# magus-architecture-review

Gather architecture evidence from the magus knowledge graph (package imports, layers, symbol callers, churn, ownership) instead of reading files. Use when discussing architecture, seams, boundaries, layering, coupling and cohesion, or domains; when checking imports or import cycles (circular dependencies); when proposing a package or directory layout or a new package; when deciding where code belongs, or whether to fold, extract or move code; when sizing the blast radius of a change or reviewing sprawl; and when judging whether a change fits or respects the existing architecture or patterns. Do NOT use to choose test boundaries (magus-test-design) or to consume magus as a Go library (magus-sdk).

Install the catalog with its provenance stamps so `magus doctor` can check for changes.

```sh
magus agent install .claude/skills
```

## What an installed copy carries

`magus agent install` writes this frontmatter above the body. `magus doctor` reads it to report whether your installed skills are current.

| field | value |
| --- | --- |
| `license` | `GPL-3.0-or-later` |
| `compatibility` | `any-agent` |
| `source` | `magus` |
| `skill-stamp-format` | `magus.skill-stamp/v1alpha1` |
| `knowledge-api-version` | `magus.knowledge/v1alpha1` |
| `skill-content` | `b0dc5f49712e` |
| `skill-variant` | `short` |

The `skill-content` digest covers the source of this skill and its reference.

## SKILL.md

```sh
magus agent install --tar | tar -xO -f - magus-architecture-review/SKILL.md
```

````markdown
# Architecture decisions from graph

Gather architecture evidence from magus: holds package imports, directory tree, declared layers, each symbol's callers, churn, ownership.

[Details](reference.md#architecture-decisions-from-the-graph)

## Fast path

Question: run; read

- what X imports; what imports X: `magus explain dir:<path>`; `imports` and `imported by` edges
- what transitively depends on X: `magus\graph().neighborhood` with `direction = magus\EdgeDirection.inward` (below); `nodes`; `outward` walks what X needs
- import cycle; would A importing B make one: `magus\graph().imports` script below; `cycle edge` lines, or `B already reaches A: true`
- layer clean: `magus\graph().layer("<name>")`; each covered Dir's `imports` against layers it may use
- what already does this; where new code belongs: `magus query "kind=symbol <name>"`; existing implementations, files
- who calls symbol: `magus explain '<symbol id>'`; `called by` symbols, `referenced by` files
- what file holds: `magus explain <path/to/file>`; `defines (N)`
- which packages central: `magus graph stats --symbols --kind dir`; `IN` column: fan-in
- how churned, owned, duplicated: `magus\history().hotspots()` / `magus\history().ownership()` / `magus\graph().duplication()`
- what breaks if I change symbol: `magus refs <symbol> --occurrences`; `N occurrence(s) in M file(s)`
- what changeset reaches: `magus affected --impact`; seed and affected projects

Symbol id: `symbol:...` from `kind=symbol` query; quote it (spaces, backticks).
Buzz call via `magus buzz` (`-e` one-liner, or script file) or `client` MCP tool; load magus-buzz-lang before writing one.
Transitive walk: save `dependents.buzz`, run `magus buzz dependents.buzz <path>`:

```buzz
import "std";
import "magus";

fun main(args: [str]) > void !> any {
    final nb = magus\graph().neighborhood(args[0], opts: magus\NeighborhoodOptions{ depth = 3, relations = [magus\RelationID.imports], direction = magus\EdgeDirection.inward });
    std\print("verdict {nb.answer.verdict}");
    foreach (n in nb.nodes) {
        std\print(n.id);
    }
}
```

`magus\graph().dir("<path>")`: same card as record: `imports`, `importedBy`, `files`, `layer`, `importsIndexed`.
`magus\graph().dirs("<glob>", opts: magus\DirsOptions{ layer = "<name>" })`: filters directories by layer, `language` or `depth`.

[Details](reference.md#fast-path-one-command-per-question)

## Check the owner before adding a file or directory

Classify the proposed path with `magus describe file <path>`. For a missing path,
start at the nearest existing parent. Compare the strongest existing owner from
`magus query "kind=symbol <concept>"` with that parent. Substitute both paths
and run the body with `client` or `magus buzz -e`.

```buzz
import "std";
import "magus";

fun main(args: [str]) > void !> any {
    final g = magus\graph();
    foreach (path in ["<existing parent>", "<candidate owner>"]) {
        final d = g.dir(path);
        std\print("{path} indexed={d.importsIndexed} layer={d.layer}");
        std\print("imports={d.imports} importedBy={d.importedBy}");
    }
}
```

Check the candidate's responsibility, callers, required imports and allowed
layers. An unindexed directory leaves dependencies unknown. Cite the best
existing file and why it fits or which dependency prevents reuse. For tests,
use `magus-test-design` to check the paired suite and its assertions. Its
`dir:<path>` lookup audits existing files and callers on request.

## Every claim carries evidence

Structure facts: imports, centrality, duplication, what move breaks.
Each fact: command that produced it, plus output ref or pasted excerpt. Drop any claim without one.
Wrong: "pkg/store is a god package and leans on pkg/config."
Right: "pkg/store has 31 importers (`magus explain dir:pkg/store`, 31 `imported by` edges) and imports pkg/config (the same card's `imports`)."
Read source only to confirm line graph pointed at; never to discover structure.

Empty or thin answer: evidence only once verdict says so:

- `importsIndexed: false` on Dir: no symbol index read that directory -> run `magus graph build`, then ask again.
- verdict `unknown`: some project had no symbol index; CLI names which. Build it, or cite answer partial, naming gap.
- `stale index` note: tree moved since last index; answer may miss new sites -> rebuild before citing.
- `absent`: verified; magus searched every index workspace declares.

[Details](reference.md#every-structural-claim-carries-its-evidence)

## Cycles, layering

No built-in cycle check; `magus\graph().imports()` maps every package to its imports; enough.
Save `cycles.buzz`.
`magus buzz cycles.buzz`: lists every import edge on cycle.
`magus buzz cycles.buzz <A> <B>`: would A importing B close one.

```buzz
import "std";
import "magus";

fun reaches(pkgs: {str: [str]}, start: str, target: str) > bool {
    final seen = mut {start: true};
    final todo = mut [start];
    while (todo.len() > 0) {
        foreach (dep in pkgs[todo.pop()!] ?? []) {
            if (dep == target) {
                return true;
            }
            if (!(seen[dep] ?? false)) {
                seen[dep] = true;
                todo.append(dep);
            }
        }
    }
    return false;
}

fun main(args: [str]) > void !> any {
    final g = magus\graph().imports();
    if (!g.indexed) {
        throw "no symbol index: build one with magus graph build";
    }
    if (args.len() == 2) {
        std\print("{args[1]} already reaches {args[0]}: {reaches(g.packages, start: args[1], target: args[0])}");
        return;
    }
    foreach (pkg, deps in g.packages) {
        foreach (dep in deps) {
            if (reaches(g.packages, start: dep, target: pkg)) {
                std\print("cycle edge: {pkg} -> {dep}");
            }
        }
    }
}
```

Move adds import edges: every caller of moved code imports new home; new home imports what code calls.
Ask two-argument form once per new edge.
Layering declared, never inferred. `magus\graph().layer("<name>")` returns Dirs declared layer covers; raises naming declared layers when name is not one.
No layers declared -> say so; do not invent from directory names.

[Details](reference.md#cycles-and-layering)

## False answers

Each: correct command in fast path.

- `magus graph stats` without `--symbols` counts no package imports -> god nodes not packages; orphans: unused spells, isolated nodes, not unimported packages.
- `--kind dir` degree counts contained files too -> many-file directory ranks high on `OUT` alone. Read `IN` for fan-in.
- `magus explain <a> --to <b>` walks edges both directions: found chain means connected, not dependent. Use `magus\graph().neighborhood` with `direction`.
- `N nodes reach this` line on `magus explain` card saturates: one-caller private helper reports over a thousand. Does not size migration; `refs --occurrences` does.
- `magus\history().affinity` pairs projects -> inside one project sees nothing.
- `hotspots` ranks generated files too: `magus describe file <path>` before calling hotspot design problem.
- `kind=owner` exists only where repo commits CODEOWNERS file; otherwise `ownership` lens: each project's primary author, `busFactor1`.
- Free-text `magus query` does not search symbols; name `kind=symbol`. `relation=imports` matches nothing without `kind=dir`.
- `magus graph deps`: declared project DAG, not package imports.

## Then: too thin for boundary

Every lens above finds too big, central, churned; none finds inverse; over-abstraction more common in young codebase.
Ask explicitly; nothing prompts it.
Boundary not free: in Go, splitting package forces exports, widening public API you meant to shrink; no churn/coupling metric records cost.

Suspect shapes, clearest first (shape: why; shown by):

- imported only from inside own subtree: parent's implementation, not boundary; every `importedBy` entry of `magus\graph().dir("<path>")` under its parent
- exactly one importer, no encapsulation behind it: file in wrong place; one `importedBy` entry; `magus explain <file>` shows definitions
- single file, single exported symbol: package name just renames one function; `files` is 1 on Dir; `magus explain <file>`

Size NOT a criterion: small is not needless. Check what package hides before proposing merge:

- One exported function over four unexported helpers: real encapsulation at any line count.
- Two importers in different trees: merge makes one depend on other.
Merge only when importers all live inside own parent and nothing exported needs exporting after merge; never because package under N lines.

[Details](reference.md#then-survey-the-opposite-what-is-too-thin-to-justify-a-boundary)

## Fold before adding

Before proposing new code, package, abstraction: show nothing does job already:

1. `magus query "kind=symbol <name>"` for each name new code would need. Try synonyms: duplicates under other names common.
2. Read `magus\graph().duplication()`: functions calling same symbols, same proportions: copied logic.
3. Place new code where `imports` of `magus\graph().dir` already cover its needs -> no new import edge.
State observed convention in proposal, plus command showing it.

[Details](reference.md#fold-before-adding)

## Placing or renaming a package

`script/propose_restructure.buzz`, in this skill's directory, proposes folds, moves and cycle breaks from the import graph. Before you propose a layout, run it with `magus buzz`, adding `-- --scope <dir>`.

Go package: `script/import_report.buzz`, same directory; run with `magus buzz`, adding `-- <package>`. Row per import: packages arriving only through it, names used, only user.
Ten packages sharing import hide it: each edge then brings in nothing alone.
Counts not sizes: size saving proved only by building with and without import.

1. Say in one sentence what package does, from its code, not its name. Sentence needs "and" -> more than one concept: list each, with files carrying it.
2. Count users: `magus explain dir:<path>`, `imported by` edges. Never guess.
3. One consumer: fold into it, then stop. Unless workspace is shrinking that consumer or fold closes a cycle: go to step 4. Per import: `magus buzz cycles.buzz <consumer> <import>`; `true` -> cycle.
4. Place each concept, not whole package. Only part fits destination -> split or regroup so each part lands where its concept lives. Check every proposed split for cycles, once per new edge.
5. Question parent too, not only where new piece goes. Home: parent already carrying its meaning; path reads as phrase. Parent mixing concepts: same problem, one level up. Nest more than one level where concepts nest.
6. Name from workspace's own words: glossary (`magus query "kind=docsection id=~glossary <word>"`), existing names. Name for what it builds or does. Before using word, check it does not already mean something else: `magus query "kind=dir <word>"`, glossary. Reject: name joining two words; category (`utils`, `common`, `core`).
7. Bring picks, never single answer. Each: call site, one line for, one against. Name each option ruled out, and why. Person picks.

[Details](reference.md#placing-or-renaming-a-package)

## Audit domain model

Census kinds, then read stats for smells:

```sh
magus query "kind=<kind>"          # the matches line is the population
magus graph stats --kind <kind>    # god nodes and orphans of that kind
magus explain "<node>"             # compare a kind's edges against a neighbor's
```

Then ask of each finding:

- Singleton kind (one member): often over-modeled. Distinct kind earned, or fold into attr on existing one?
- Two kinds with near-identical population AND edge shape: maybe one concept, two names. Keep distinct only if PROVENANCE differs.
- ORPHAN (nothing links to it): dead weight or missing edge; decide which.
- NODE LABEL varying by checkout (worktree name where stable module name belongs): identity smell.
Kind or edge earns place only by answering question others cannot.
Prefer folding into existing mechanism over adding one.

[Details](reference.md#audit-the-domain-model-itself)

## When not to build

Mechanism that acts (guard, refusal, cancellation, auto-fix): judged on wrong firings.
Name two cases its predicate cannot separate, and cost of guessing each wrong.
When it cannot separate them -> do not build it.
Wrong firings cost more: gaps get noticed; crying-wolf check teaches routing around it.

[Details](reference.md#say-when-not-to-build-it)

## Verify change

After restructuring: `magus graph diff --rev <base> -o markdown` lists domain nodes, edges added, removed, altered.
Base built without symbols -> rerun cycle script for import edges.
Then `magus affected ci` proves affected projects still pass.

[Details](reference.md#verify-the-change)

## Never render graph

magus emits, never renders; offer export: `magus graph export --symbols -o json` (or `-o graphml`) for Gephi, yEd, or browser graph tool.
Without `--symbols`, export has no package imports.

[Details](reference.md#do-not-render-the-graph-yourself)

## Further reading

- [What only looks like an answer](reference.md#what-only-looks-like-an-answer)
````

## reference.md

```sh
magus agent install --tar | tar -xO -f - magus-architecture-review/reference.md
```

````markdown
# magus-architecture-review reference

## Contents

- Architecture decisions from the graph
- Fast path: one command per question
- Every structural claim carries its evidence
- Cycles and layering
- What only looks like an answer
- Then survey the opposite: what is too thin to justify a boundary
- Fold before adding
- Placing or renaming a package
- Audit the domain model itself
- Say when not to build it
- Verify the change
- Do not render the graph yourself

## Architecture decisions from the graph

magus already holds the workspace's structure: which package imports which, the
directory tree, declared layers, each symbol's callers, churn, and ownership. Gather
architecture evidence from it, not by reading files. A structure claim
built from Read and Grep is a sample of what you happened to open; the graph holds
every package.

## Fast path: one command per question

| question | run | read |
| --- | --- | --- |
| what does X import; what imports X | `magus explain dir:<path>` | the `imports` and `imported by` edges |
| what transitively depends on X | `magus\graph().neighborhood` with `direction = magus\EdgeDirection.inward` (below) | `nodes`; `outward` walks what X needs |
| is there an import cycle; would A importing B make one | the `magus\graph().imports` script below | `cycle edge` lines, or `B already reaches A: true` |
| is this layer clean | `magus\graph().layer("<name>")` | each covered Dir's `imports` against the layers it may use |
| what already does this; where does new code belong | `magus query "kind=symbol <name>"` | existing implementations and their files |
| who calls this symbol | `magus explain '<symbol id>'` | `called by` symbols and `referenced by` files |
| what a file holds | `magus explain <path/to/file>` | `defines (N)` |
| which packages are central | `magus graph stats --symbols --kind dir` | the `IN` column: fan-in |
| how churned, owned or duplicated | `magus\history().hotspots()` / `magus\history().ownership()` / `magus\graph().duplication()` | each metric |
| what breaks if I change a symbol | `magus refs <symbol> --occurrences` | `N occurrence(s) in M file(s)` |
| what a changeset reaches | `magus affected --impact` | the seed and affected projects |

A symbol id is the `symbol:...` id a `kind=symbol` query prints; quote it, since it
holds spaces and backticks.

Run a Buzz call through `magus buzz` (`-e` for a one-liner, or a script file) or
the `client` MCP tool. Load magus-buzz-lang before writing one. Save
the transitive walk as `dependents.buzz` and run `magus buzz dependents.buzz <path>`:

```buzz
import "std";
import "magus";

fun main(args: [str]) > void !> any {
    final nb = magus\graph().neighborhood(args[0], opts: magus\NeighborhoodOptions{ depth = 3, relations = [magus\RelationID.imports], direction = magus\EdgeDirection.inward });
    std\print("verdict {nb.answer.verdict}");
    foreach (n in nb.nodes) {
        std\print(n.id);
    }
}
```

`magus\graph().dir("<path>")` is the same card as a record: `imports`, `importedBy`,
`files`, `layer`, and `importsIndexed`. `magus\graph().dirs("<glob>", opts:
magus\DirsOptions{ layer = "<name>" })` filters directories by layer, `language` or
`depth`.

## Every structural claim carries its evidence

A proposal states facts about structure: what imports what, what is central, what is
duplicated, what a move breaks. Attach to EACH fact the command that produced it and
its output ref or a pasted excerpt. Drop any claim without one.

WRONG: "pkg/store is a god package and leans on pkg/config."
CORRECT: "pkg/store has 31 importers (`magus explain dir:pkg/store`, 31 `imported
by` edges) and imports pkg/config (the same card's `imports`)."

Read source only to confirm a specific line the graph already pointed at. Never read
files to discover structure: a directory listing, a grep for `import`,
or opening each package in turn finds what you opened and misses the rest.

An empty or thin answer is evidence only once its verdict says so:

- `importsIndexed: false` on a Dir means no symbol index read that directory. Run
  `magus graph build`, then ask again.
- A verdict of `unknown` means some project had no symbol index; the CLI names
  which. Build it, or cite the answer as partial and name the gap.
- A `stale index` note means the tree moved since the last index. The answer may
  miss new sites; rebuild before you cite it.
- `absent` is verified: magus searched every index the workspace declares.

## Cycles and layering

There is no built-in cycle check. `magus\graph().imports()` maps every package to
the packages it imports, which is enough. Save this as `cycles.buzz`. Run
`magus buzz cycles.buzz` to list every import edge that sits on a cycle. Run
`magus buzz cycles.buzz <A> <B>` to ask whether A importing B would close one.

```buzz
import "std";
import "magus";

fun reaches(pkgs: {str: [str]}, start: str, target: str) > bool {
    final seen = mut {start: true};
    final todo = mut [start];
    while (todo.len() > 0) {
        foreach (dep in pkgs[todo.pop()!] ?? []) {
            if (dep == target) {
                return true;
            }
            if (!(seen[dep] ?? false)) {
                seen[dep] = true;
                todo.append(dep);
            }
        }
    }
    return false;
}

fun main(args: [str]) > void !> any {
    final g = magus\graph().imports();
    if (!g.indexed) {
        throw "no symbol index: build one with magus graph build";
    }
    if (args.len() == 2) {
        std\print("{args[1]} already reaches {args[0]}: {reaches(g.packages, start: args[1], target: args[0])}");
        return;
    }
    foreach (pkg, deps in g.packages) {
        foreach (dep in deps) {
            if (reaches(g.packages, start: dep, target: pkg)) {
                std\print("cycle edge: {pkg} -> {dep}");
            }
        }
    }
}
```

A move adds import edges. Every package that calls the moved code now imports its
new home, and the new home imports whatever the code calls. Ask the two-argument
form once per new edge. `refs --occurrences` lists the calling files,
and so the packages a move touches.

Layering is declared, never inferred. `magus\graph().layer("<name>")` returns the Dirs a
declared layer covers, and raises naming the declared layers when the name is not
one. With no layers declared, say so; do not invent them from directory names.

## What only looks like an answer

Each of these has a correct command in the fast path.

- `magus graph stats` without `--symbols` counts no package imports, so its god
  nodes are not packages. Its orphans are unused spells and isolated nodes, not
  unimported packages.
- `--kind dir` degree counts contained files too, so a directory of many files
  ranks high on `OUT` alone. Read `IN` for fan-in.
- `magus explain <a> --to <b>` walks edges in both directions. A found chain says
  two nodes connect, not that one depends on the other. Use `magus\graph().neighborhood`
  with a `direction`.
- The `N nodes reach this` line on an `magus explain` card saturates: a private
  helper with one caller reports over a thousand. It does not size a migration;
  `refs --occurrences` does.
- `magus\history().affinity` pairs PROJECTS, so inside one project it sees
  nothing.
- `hotspots` ranks generated files too. Run `magus describe file <path>` before
  calling a hotspot a design problem.
- `kind=owner` exists only where the repo commits a CODEOWNERS file. Otherwise use
  the `ownership` lens: each project's primary author and `busFactor1`.
- Free-text `magus query` does not search symbols; name `kind=symbol`.
  `relation=imports` matches nothing without `kind=dir`.
- `magus graph deps` is the declared project DAG, not package imports.

## Then survey the opposite: what is too thin to justify a boundary

Every lens above finds something too big, too central, or too churned. None finds
the inverse, and over-abstraction is the more common failure in a young codebase.
Ask it explicitly; nothing prompts it.

A boundary is not free. In Go every package boundary FORCES an export:
a helper that would be lowercase inside one package must be capitalized to cross
into another. So splitting files into packages to "organize" them WIDENS the
public API you were trying to keep small, and each new export is a name you
must justify, document, and keep stable. The cost is paid per boundary, and no
churn or coupling metric records it.

The shapes worth flagging, most clearly wrong first:

| shape | why it is suspect | shown by |
| --- | --- | --- |
| imported only from inside its own subtree | it is a parent's implementation, not a boundary | every `importedBy` entry of `magus\graph().dir("<path>")` sits under its parent |
| exactly one importer, and no encapsulation behind it | a file in the wrong place | one `importedBy` entry; `magus explain <file>` shows what it defines |
| single file, single exported symbol | the package name is a second name for one function | `files` is 1 on the Dir; `magus explain <file>` |

Size is NOT a column: small is not needless. Check what a package HIDES before
proposing a merge:

- One exported function over four unexported helpers is real encapsulation at any
  line count.
- Two importers in different trees means a merge makes one depend on the other.

WRONG: proposing a merge because a package is under N lines.
CORRECT: proposing a merge because its importers all live inside its own parent,
and nothing it exports would need to be exported once merged.

## Fold before adding

Before proposing new code, a new package, or a new abstraction, show that nothing
already does the job:

1. `magus query "kind=symbol <name>"` for each name the new code would need. Try
   synonyms; a second implementation under another name is the common case.
2. Read `magus\graph().duplication()`: functions that call the same
   symbols in the same proportions, which is what copied logic looks like.
3. Place new code where the `imports` of `magus\graph().dir` already cover what it
   needs, so the change adds no import edge.

A suggestion that follows the workspace's own conventions costs less than
an imported ideal. State the observed convention in the proposal, with the
command that shows it.

## Placing or renaming a package

`script/propose_restructure.buzz`, in this skill's directory, proposes folds, moves and cycle breaks from the import graph. Before you propose a layout, run it with `magus buzz`, adding `-- --scope <dir>`.

For a Go package, `script/import_report.buzz` beside it shows what each import brings in. Run it with `magus buzz`, adding `-- <package>`. Each row is one import: the packages that arrive only through it, how many of its names are used, and the only user when there is one. Ten packages that share an import hide it, because each of those imports then brings in nothing alone. The counts are not sizes: only building with and without the import proves a size saving.

1. Say what the package does in one sentence, from its code, not its name. If the sentence needs "and", the package holds more than one concept: list each concept and the files that carry it. The name can mislead; the code cannot.
2. Count its users with `magus explain dir:<path>` and read the `imported by` edges. Never guess the count. Every importer must reach across the boundary, so the count prices it.
3. One consumer: fold the package into that consumer, and stop. Unless the workspace is trying to shrink that consumer, or folding would create an import cycle, go to step 4. Check each import of the package with `magus buzz cycles.buzz <consumer> <import>`; `true` means a cycle.
4. Place each concept, not the package. When only part of a package belongs where it is going, split or regroup it so each part lands where its concept lives. A package holding a run-outcome store, a shard planner and change tags only partly belongs with change history: the tags go there, and the store and the planner go where their own concepts live. Check every proposed split for cycles, once per new edge.
5. Question the parent too, not only where the new piece goes. Give each part a home under a parent that already carries its meaning, so the path reads as a phrase. A parent that mixes concepts is the same problem one level up. Nest more than one level where the concepts nest.
6. Take the name from the workspace's own words: its glossary (`magus query "kind=docsection id=~glossary <word>"`) and the names it already uses. Name it for what it builds or does. Before using a word, check that it does not already mean something else, with `magus query "kind=dir <word>"` and the glossary. Reject a name that joins two words, and a category such as `utils`, `common` or `core`.
7. Bring picks, never a single answer. For each option, give its call site, one line for it and one line against it. Name each option ruled out and why. The person picks, because placement changes the import graph and the public API.

## Audit the domain model itself

The graph is also a lens on its OWN abstractions: use it to scrutinize kinds,
names, and boundaries, not just code layout. Census the kinds, then read the
stats for smells (see the magus-query skill for the query syntax):

```sh
magus query "kind=<kind>"          # the matches line is the population
magus graph stats --kind <kind>    # god nodes and orphans of that kind
magus explain "<node>"             # compare a kind's edges against a neighbor's
```

Then ask of each finding:

- A SINGLETON kind (one member) is often over-modeled. Does it earn a distinct
  kind, or fold into an attr on an existing one?
- Two kinds with near-identical population AND edge shape may be one concept under
  two names. Keep them distinct only if their PROVENANCE differs: a kind
  whose every instance is derivable from another kind's attr fails that test and
  should fold.
- An ORPHAN (nothing links to it) is dead weight or a missing edge; decide
  which; an undeclared-but-available builtin is neither.
- A NODE LABEL that varies by checkout (a worktree name where a stable module name
  belongs) is an identity smell, even when the ID is stable.

A kind or edge earns its place only by answering a question the others cannot.
Prefer folding into an existing mechanism over adding one (pre-1.0: break
freely).

## Say when not to build it

A mechanism that ACTS (a guard, a refusal, a cancellation, an auto-fix) is judged on
its wrong firings. Name the two cases its predicate cannot separate and the cost of
guessing each wrong. When it cannot separate them, do not build it, and say so rather
than shipping a check that fires on the wrong one.

Wrong firings are the expensive direction: a gap gets noticed, while a check that
cries wolf teaches people to route around it, taking the real findings with it.

## Verify the change

After restructuring, show the impact in graph terms. `magus graph diff --rev <base>
-o markdown` lists the domain nodes and edges the change added, removed, or
altered, which suits a PR description. It builds the base without
symbols, so rerun the cycle script for import edges. Then run `magus affected ci`
to prove the affected projects still pass.

## Do not render the graph yourself

magus emits; it does not render. To look at structure, offer an export:
`magus graph export --symbols -o json` (or `-o graphml`) for Gephi, yEd, or a
browser graph tool. Without `--symbols` the export has no package imports;
do not hand-draw diagrams of what the graph already knows.
````

