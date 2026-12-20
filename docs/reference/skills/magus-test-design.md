---
title: magus-test-design
generated_from: internal/agent/skills/magus-test-design/SKILL.md
description: "Choose unit, integration, or end-to-end test boundaries from the magus graph and runtime behavior."
tags: [agents, skills, magus-test-design]
---

# magus-test-design

Choose unit, integration, or end-to-end test boundaries from the magus graph and runtime behavior. Use when designing, writing, or reviewing tests that require a real/fake/stub decision, complete observable assertions, or a coverage-gap assessment. Do not use merely to execute or diagnose tests (magus-run), or to choose package seams (magus-architecture-review).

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
| `skill-content` | `be5219aa840a` |
| `skill-variant` | `short` |

The `skill-content` digest covers the source of this skill and its reference.

## SKILL.md

```sh
magus agent install --tar | tar -xO -f - magus-test-design/SKILL.md
```

```markdown
# Test design

Choose test boundary from behavior that must be proved, not package, directory, or test target name.
Use when tier, real/fake/stub choice, what test must assert, or coverage placement is undecided or under review.
Do not use:

- routine writing of already-scoped test;
- to run or diagnose tests (`magus-run` owns that);
- to choose package boundary (`magus-architecture-review` owns that). Pair with architecture review only when refactor deliberately makes code easier to test.

Observes evidence, recommends; does not choose test policy, enable service, create credentials, or decide what runs locally, on commit, in host CI.

[Details](reference.md#designing-tests-from-observable-boundaries)

## Find the closest existing case

State the trigger, expected result and visible side effects. Planning runs
the embedded decision for new paths. Reuse that evidence.

For a requested audit, run the [placement lookup](reference.md) with
`-- dir:<path>`. It finds direct indexed files, owners, code splits and
test candidates. Review other references separately. For a proposed
change, use the same lookup with the source, known suites and test role.

Follow `splits` both ways. Repeat with a paired path or another suite from
`magus refs '<exact symbol id>'`, including external suites and build variants.
Inspect the fixture and assertions. A reference or pair suggests a candidate,
and runtime discovery can find cases with no static callers. Report stale,
partial or unknown results. If the graph lacks the file, check the nearest
indexed parent with `magus-architecture-review` and name the gap.

- Same setup and contract already covered? Stop.
- Same trigger with a missing effect? Extend the assertion. For another input
  with the same setup, prefer a row in the existing case.
- Add a separate test only for an independent failure or setup that the existing
  case cannot express clearly. Name the difference.

Find the target with `magus describe targets -o name`. Check enabled options
with `magus describe target <target> <project>`. Give a runnable selector and
verify the execution log names the expected case. Zero selected proves nothing.
A tag, filename or target controls selection. Classify the boundary by the
behavior the case actually exercises.

## Closest falsifying boundary

Tier: contract about; keep real

- Unit: one owned, deterministic decision; values and local state establishing its invariant; no live external service, credentials, or ambient environment
- Integration: real component/service boundary, binding, or durable effect that must participate to prove contract; named collaborators, services, what each needs to start and sign in
- End-to-end: user-visible workflow depending on real dispatch, runtime or process behavior, scheduler, durable state, or other boundary lower tiers cannot establish; in-scope workflow and observable output

Unit test reimplementing collaborator: false reassurance.
End-to-end test only checking local branch: slow, repeats lower tier's check.
State what test does not prove, and where that coverage belongs.

[Details](reference.md#select-the-closest-boundary-that-can-falsify-the-contract)

## Execution conditions

Every recommended test: report evidence; do not decide policy:

- real external services, credentials, login, fixtures, environment;
- whether developer can run it locally from normal checkout; setup needed when not;
- expected cost: time, compute, network, money, shared-state risk;
- declared target or explicit invocation showing them.

Test needing real service, secret, or externally prepared environment is not unit test: classify boundary, state what it needs.
Never assume integration or end-to-end tests opt-in, scheduled, or excluded from commits or pull requests.
Recommend run scope from observed cost and prerequisites; user chooses policy.

[Details](reference.md#make-execution-conditions-visible)

## Which collaborators are real

Keep a collaborator real when its behavior is the claim. To check a retry
decision, supply a timeout through a stub or controlled fake. To prove the
client actually retries, observe requests through the real client. A mock
expectation alone cannot establish delivery. Name what each substitute
preserves and what it could hide.

Never add interface only to mock something; earns place only when shipped boundary meaningful alone.
Existing concrete collaborator or test setup may falsify contract at selected tier -> say so: do not add or widen `<seam/interface>`; test through `<existing boundary>`.

[Details](reference.md#decide-which-collaborators-are-real)

## Assert what caller can observe

Compare complete normalized result or state: structured output, persisted state, emitted events, relevant side effects.
Do not stop at one field, success boolean, or call count when contract is richer.
Normalize values varying between runs at boundary (temporary paths, timestamps, unordered traversal, generated IDs); assert volatile invariants separately.
Never normalize ordering, errors, or state changes contract includes.
Internal setup fits only narrow owned unit invariant.

[Details](reference.md#assert-what-the-caller-can-observe)

## Comparing placement over time

For a matched group of known suites, run the same script in each clean,
indexed checkout. Pass two arguments after `--`, the exact parser version
and build configuration. Keep the first JSON inventory. On the second run,
pass it as the third argument. Supply verified old-to-new paths in
`renames` for moved sources and suites. Leave unknown identities unmapped.

Count each supplied suite once. Declared test splits and static references
can overlap. Unknown means neither was observed. Report graph or history
errors as unavailable. Never infer language, correctness or assertion
coverage from a name or relationship. Check case additions, extensions,
boundaries and collaborator changes separately. Churn and co-changes only
suggest where to look.

## Deliver

Each behavior, report:

1. Observable contract, crossed system boundary.
2. Evidence used, including index or runtime gaps.
3. Recommended tier, why it can falsify contract.
4. Collaborator matrix: `collaborator -> real/fake/stub -> reason -> contract check`.
5. What test asserts in full after normalizing; volatile invariants separately.
6. Existing case path and name, smallest missing assertion or reason for a separate case in local style.
7. Whether existing boundary suffices, or independent reason shipped code needs new or wider one.
8. How it runs: prerequisites, whether developer reproduces it locally, cost, observed target or invocation.
9. Owning Magus test target, final affected-CI route, complementary coverage.

Run -> `magus-run`. Skill chooses proof; never bypasses Magus with raw language test commands.

[Details](reference.md#deliver-the-recommendation)

## Further reading

- [Evidence gate for delegated work](reference.md#evidence-gate-for-delegated-work)
```

## reference.md

```sh
magus agent install --tar | tar -xO -f - magus-test-design/reference.md
```

````markdown
# Placement lookup

Use the [test design skill](SKILL.md) to decide what to check. For a
requested lookup, review the Buzz below and pass the quoted program
to `magus buzz -e '<program>' -- dir:<path>` from the workspace root.

- Audit one directory with `-- dir:src`. No edits to the script are needed.
  The graph may refresh its symbol index. The lookup reads direct indexed
  source files and skips missing files and declared outputs. It shows 20
  rows at a time. Use the next offset it prints, such as `-- dir:src 20`.
- For a proposal, replace `source` and `suites`, set `addingTest` to the
  proposed role and omit the arguments. Leave `suites` empty when unknown.
- For a trend, supply the same inventory and pass the parser, build and
  optional prior inventory as described in [the comparison](SKILL.md#comparing-placement-over-time).

Only graph splits classified as tests identify suites in an audit.
Other files can still be tests. The report counts distinct files with
a static link from a suite, including those with a split. It shows one
candidate and one example of other references per row. Inspect the
rest with `magus explain file:<path>` and `magus refs '<symbol id>'`.
Check ownership and compare assertions before recommending a move.
Unknown pairs and incomplete indexes leave coverage open.

```buzz
import "std";
import "magus";
import "vcs";
import "encoding/json";

// begin placement
fun placement(splits: [str], refs: {str: str}, addingTest: bool) > str {
    var candidate = "";
    var reason = "";
    foreach (suite in splits) {
        if (refs[suite] -> symbol) {
            candidate = suite;
            reason = "splits, references {symbol}";
            break;
        }
    }
    if (candidate == "" and splits.len() > 0) {
        candidate = splits[0];
        reason = "splits";
    }
    if (candidate == "" and refs.len() > 0) {
        candidate = refs.keys().cloneMutable().sort(fun (a: str, b: str) > bool => a < b)[0];
        reason = "references {refs[candidate]!}";
    }
    if (candidate == "") { return "paired test unknown"; }
    final next = if (addingTest) ". Compare the trigger and effects. Extend only for a gap. Separate distinct setups or failures." else "";
    return "test candidate {candidate} ({reason}){next}";
}
// end placement

// begin trend
fun totals(roles: {str:str}) > str {
    var declared = 0;
    var staticRefs = 0;
    var unknown = 0;
    foreach (role in roles.values()) {
        if (role == "declared" or role == "both") { declared += 1; }
        if (role == "static" or role == "both") { staticRefs += 1; }
        if (role == "unknown") { unknown += 1; }
    }
    final n = roles.len();
    return "declared {declared}/{n}, static {staticRefs}/{n}, unknown {unknown}/{n}";
}

fun trend(before: [{str:str}], after: [{str:str}], renames: {str:str}) > str {
    final gap = "comparison unavailable";
    foreach (sample in [before, after]) {
        if (sample.len() != 2 or sample[1].len() == 0) { return "{gap}, missing inventory"; }
        foreach (role in sample[1].values()) {
            if (["declared", "static", "both", "unknown"].indexOf(role) == null) {
                return "{gap}, invalid relationship";
            }
        }
    }
    final a = before[0];
    final b = after[0];
    foreach (key in ["revision", "source", "project", "parser", "build"]) {
        if ((a[key] ?? "").trim() == "" or (b[key] ?? "").trim() == "") {
            return "{gap}, missing {key}";
        }
        if (key != "revision" and key != "source" and a[key] != b[key]) {
            return "{gap}, different {key}";
        }
    }
    final base = a["revision"]!;
    final head = b["revision"]!;
    if (base == head) { return "{gap}, same revision"; }
    final source = a["source"]!;
    if ((renames[source] ?? source) != b["source"]) { return "{gap}, different source"; }
    final seen: mut {str:bool} = mut {};
    final moved: mut {str:str} = mut {};
    if (source != b["source"]) { moved[source] = b["source"]!; }
    foreach (path in before[1].keys()) {
        final current = renames[path] ?? path;
        if (seen.hasKey(current) or !after[1].hasKey(current)) {
            return "{gap}, suite identity mismatch at {path}";
        }
        seen[current] = true;
        if (path != current) { moved[path] = current; }
    }
    if (seen.len() != after[1].len()) { return "{gap}, different suite scope"; }
    return "{base} {totals(before[1])} -> {head} {totals(after[1])}, renames {moved.len()} {moved}";
}
// end trend

// begin audit
object Link {
    source: str,
    target: str,
    relation: str,
    role: str = "",
}

fun audit(scope: str, files: {str:str}, edges: [Link], names: {str:str}, offset: int = 0) > str {
    final tests: mut {str:bool} = mut {};
    final pairs: mut {str:mut [str]} = mut {};
    final owners: mut {str:str} = mut {};
    final roots: mut {str:str} = mut {};
    final defs: mut {str:mut [str]} = mut {};
    final uses: mut {str:mut [str]} = mut {};
    foreach (edge in edges) {
        final id = edge.source;
        final to = edge.target;
        if (edge.relation == "owns") {
            owners[to] = (owners[to] ?? "") + " {id}";
        }
        if (!files.hasKey(id)) { continue; }
        if (edge.relation == "splits") {
            if (edge.role == "test") {
                tests[id] = true;
                if (!pairs.hasKey(to)) { pairs[to] = mut []; }
                pairs[to]!.append(id.sub(5));
            }
            if (edge.role == "concept" and files.hasKey(to)) { roots[id] = to; }
        }
        if (edge.relation == "defines") {
            if (!defs.hasKey(id)) { defs[id] = mut []; }
            defs[id]!.append(to);
        }
        if (edge.relation == "references") {
            if (!uses.hasKey(to)) { uses[to] = mut []; }
            uses[to]!.append(id);
        }
    }
    final lines: mut [str] = mut [];
    var unknown = 0;
    var referenced = 0;
    foreach (id, project in files) {
        if (tests.hasKey(id)) { continue; }
        final splits = pairs[id] ?? [];
        final refs: mut {str:str} = mut {};
        final callers: mut {str:str} = mut {};
        if (defs[id] -> symbols) {
            foreach (symbol in symbols) {
                if (uses[symbol] -> sites) {
                    foreach (site in sites) {
                        if (site == id) { continue; }
                        final name = names[symbol] ?? symbol;
                        if (tests.hasKey(site)) { refs[site.sub(5)] = name; }
                        else { callers[site.sub(5)] = name; }
                    }
                }
            }
        }
        if (refs.len() > 0) { referenced += 1; }
        if (splits.len() == 0 and refs.len() == 0) { unknown += 1; }
        final owner = owners[id] ?? owners[scope] ?? " owner unknown";
        var line = "{id} project {project}{owner}";
        if (roots[id] -> root) { line += ", compare concept split with {root}"; }
        line += ", " + placement(splits, refs: refs, addingTest: false);
        if (splits.len() + refs.len() > 1) { line += " [{splits.len()} splits, {refs.len()} referencing suites]"; }
        if (callers.len() > 0) {
            final example = callers.keys().cloneMutable().sort(fun (a: str, b: str) > bool => a < b)[0];
            line += ", other references (role unknown) {callers.len()}, e.g. {example} uses {callers[example]!}";
        }
        lines.append(line);
    }
    final ordered = lines.sort(fun (a: str, b: str) > bool => a < b);
    if (offset > 0 and offset >= ordered.len()) { return "audit offset {offset} outside {ordered.len()} rows"; }
    final page = ordered.sub(offset, len: if (ordered.len() - offset > 20) 20 else ordered.len() - offset);
    final next = offset + page.len();
    final more = if (next < ordered.len()) "\n{ordered.len() - next} more, rerun with -- {scope} {next}" else "";
    return "{scope} indexed sources {files.len()}, test splits {tests.len()}, referenced by test splits {referenced}/{lines.len()}, unknown pairs {unknown}/{lines.len()}\n" +
        page.join("\n") + more + "\nCheck the source boundary, test setup and assertions before extending a case. Unknown pairs need a runtime or wider lookup.";
}
// end audit

fun main(args: [str]) > void !> any {
    final source = "<existing source>";
    final suites = ["<candidate suite>"];
    final renames: {str:str} = {};
    final addingTest = true;
    if (args.len() > 0 and args[0].startsWith("dir:")) {
        final scope = args[0];
        final offset = if (args.len() == 2) (std\parseInt(args[1]) ?? -1) else 0;
        if (args.len() > 2 or scope.sub(4).trim() == "" or offset < 0) {
            throw "audit needs dir:<path> and an optional nonnegative offset";
        }
        final g = magus\graph();
        if (!g.indexed) { throw "audit unavailable, missing index for {scope}"; }
        final view = g.neighborhood(scope, opts: magus\NeighborhoodOptions{ depth = 2, relations = [
            magus\RelationID.contains, magus\RelationID.owns, magus\RelationID.splits,
            magus\RelationID.defines, magus\RelationID.references
        ] });
        if (view.focus != scope) { throw "audit unavailable, no exact match for {scope}"; }
        final paths: mut [str] = mut [];
        final names: mut {str:str} = mut {};
        final files: mut {str:str} = mut {};
        foreach (node in view.nodes) { names[node.id] = node.label; }
        foreach (edge in view.links) {
            if (edge.source == scope and edge.relation.value == "contains" and edge.target.startsWith("file:")) {
                paths.append(edge.target.sub(5));
            }
        }
        if (paths.len() == 0) { throw "audit unavailable, no indexed files in {scope}"; }
        foreach (file in magus\describe.file(paths).files) {
            if (file.exists and file.role == "source") { files["file:{file.path}"] = file.project; }
        }
        if (files.len() == 0) { throw "audit unavailable, no existing source in {scope}"; }
        if (view.answer.verdict.value == "unknown") { std\print("partial graph {view.answer.reason.value}"); }
        var gaps = 0;
        foreach (gap in g.gaps) {
            if (files.values().indexOf(gap.project.path) != null) {
                gaps += 1;
                if (gaps <= 3) { std\print("partial index {gap.language} {gap.detail}"); }
            }
        }
        if (gaps > 3) { std\print("{gaps - 3} more index gaps, inspect graph gaps"); }
        if (view.answer.staleIndexes.len() > 0) { std\print("stale indexes {view.answer.staleIndexes.len()}"); }
        final links: mut [Link] = mut [];
        foreach (edge in view.links) {
            if (files.hasKey(edge.source) or edge.relation.value == "owns") {
                links.append(Link{ source = edge.source, target = edge.target, relation = edge.relation.value, role = edge.attrs["class"] ?? "" });
            }
        }
        std\print(audit(scope, files: files, edges: links, names: names, offset: offset));
        return;
    }
    final g = magus\graph();
    final card = g.explain("file:{source}");
    final splits: mut [str] = mut [];
    final declared: mut [str] = mut [];
    final refs: mut {str: str} = mut {};
    var partial = false;
    foreach (edge in card.@"in") {
        if (edge.relation.value != "splits" or !edge.other.startsWith("file:")) { continue; }
        final suite = edge.other.sub(5);
        final role = edge.attrs["class"] ?? "";
        if (role == "test") { declared.append(suite); }
        if (role == "test" or (role == "" and suites.indexOf(suite) != null)) {
            splits.append(suite);
        }
    }
    foreach (edge in card.@"out") {
        if (edge.relation.value != "defines") { continue; }
        final sites = g.refs(edge.other);
        if (sites.answer.staleIndexes.len() > 0 or sites.fileCount > sites.refs.len()) { partial = true; }
        foreach (site in sites.refs) {
            if (suites.indexOf(site.file) != null or splits.indexOf(site.file) != null) {
                refs[site.file] = edge.otherLabel;
            }
        }
    }
    if (args.len() == 0) {
        std\print(placement(splits, refs: refs, addingTest: addingTest));
        return;
    }
    final gap = "comparison unavailable";
    if (args.len() < 2 or args.len() > 3 or args[0].trim() == "" or args[1].trim() == "") {
        throw "{gap}, supply parser and build identifiers and optional prior inventory";
    }
    final revision = vcs\commit().value;
    if (revision == null or (vcs\isDirty().value ?? true)) { throw "{gap}, need clean pinned revision"; }
    if (!g.indexed or partial) { throw "{gap}, missing, partial or stale index"; }
    final files = magus\describe.file([source] + suites).files;
    if (files.len() != suites.len() + 1 or suites.len() == 0) { throw "{gap}, missing files"; }
    final project = files[0].project;
    foreach (gapInfo in g.gaps) {
        if (gapInfo.project.path == project and gapInfo.language == card.node.attrs["language"]) {
            throw "{gap}, {gapInfo.language} index {gapInfo.detail}";
        }
    }
    final roles: mut {str:str} = mut {};
    foreach (file in files) {
        final path = file.path;
        if (file.project != project or !file.exists or file.role != "source") {
            throw "{gap}, {path} must be an existing source in {project}";
        }
        if (path == source) { continue; }
        final paired = declared.indexOf(path) != null;
        roles[path] = if (refs.hasKey(path)) (if (paired) "both" else "static") else (if (paired) "declared" else "unknown");
    }
    if (roles.len() != suites.len()) { throw "{gap}, duplicate or missing suite"; }
    final meta = {"revision": revision!.id, "project": project, "source": source, "parser": args[0], "build": args[1]};
    final sample = [meta, roles];
    if (args.len() == 2) { std\print(json\stringify(sample)); return; }
    final prior: [{str:str}] = json\parse(args[2]) catch [];
    if (prior.len() != 2) { throw "{gap}, missing prior inventory"; }
    final pin = prior[0]["revision"] ?? "";
    final base = vcs\commit(pin).value;
    if (base == null or base!.id != pin) { throw "{gap}, missing pinned history"; }
    std\print(trend(prior, after: sample, renames: renames));
}
```

## Contents

- Designing tests from observable boundaries
- Select the closest boundary that can falsify the contract
- Make execution conditions visible
- Decide which collaborators are real
- Assert what the caller can observe
- Deliver the recommendation
- Evidence gate for delegated work

## Designing tests from observable boundaries

Choose a test boundary from the behavior that must be proved, not from the package,
directory, or test target name. Use this skill when the tier, the real/fake/stub
choice, what the test must assert, or where coverage goes is undecided or
under review.

Do not use it:

- for routine writing of an already-scoped test;
- to run or diagnose tests (`magus-run` owns that);
- to choose a package boundary (`magus-architecture-review` owns that). Pair it
  with architecture review only when a refactor deliberately makes code easier to test.

This skill observes evidence and recommends. It does not choose the repository's
test policy, enable a service, create credentials, or decide what runs locally, on a
commit, or in host CI.

## Select the closest boundary that can falsify the contract

| Tier | The contract is about | Keep real |
| --- | --- | --- |
| Unit | one owned, deterministic decision | values and local state that establish its invariant; it should not require a live external service, credentials, or ambient environment |
| Integration | a real component/service boundary, binding, or durable effect that must participate to prove the contract | the named collaborators and services, and what each needs to start and sign in |
| End-to-end | a user-visible workflow that depends on real dispatch, runtime or process behavior, a scheduler, durable state, or another boundary lower tiers cannot establish | the in-scope workflow and observable output |

A unit test that reimplements a collaborator falsely reassures. An end-to-end test
that only checks a local branch is slow and repeats a lower tier's check. State what
the test does not prove and where that coverage belongs.

## Make execution conditions visible

For every recommended test, report the evidence; do not decide policy:

- real external services, credentials, login, fixtures, or environment;
- whether a developer can run it locally from a normal checkout, and the setup it
  needs when they cannot;
- expected cost: time, compute, network, money, or shared-state risk;
- the declared target or explicit invocation that shows them.

A test that needs a real service, secret, or externally prepared environment is not
a unit test: classify the boundary and state what it needs. Never assume
integration or end-to-end tests are opt-in, scheduled, or excluded from commits or
pull requests. Recommend a run scope from the observed cost and prerequisites; the
user makes the policy choice.

## Decide which collaborators are real

Keep a collaborator real when its behavior is the claim. To check a retry
decision, supply a timeout through a stub or controlled fake. To prove the
client actually retries, observe requests through the real client. A mock
expectation alone cannot establish delivery. Name what each substitute
preserves and what it could hide.

Never add an interface only to mock something. It earns its place only when the
shipped boundary is meaningful on its own.

An existing concrete collaborator or test setup may falsify the contract at the
selected tier. Then say so: **do not add or widen `<seam/interface>`; test through
`<existing boundary>`**.

## Assert what the caller can observe

Compare the complete normalized result or state: structured output, persisted
state, emitted events, relevant side effects. Do not stop at one field, a success
boolean, or a call count when the contract is richer.

Normalize values that vary between runs at the boundary (temporary paths, timestamps,
unordered traversal, generated IDs), and assert volatile invariants separately.
Never normalize ordering, errors, or state changes the contract includes. Internal
setup fits only a narrow owned unit invariant.

## Deliver the recommendation

Report, for each behavior:

1. Observable contract and crossed system boundary.
2. Evidence used, including index or runtime gaps.
3. Recommended tier and why it can falsify the contract.
4. Collaborator matrix: `collaborator -> real/fake/stub -> reason -> contract check`.
5. What the test asserts in full, after normalizing, and the volatile invariants separately.
6. Existing case path and name, smallest missing assertion or reason for a separate case in local style.
7. Whether an existing boundary suffices, or the independent reason the shipped code
   needs a new or wider one.
8. How it runs: prerequisites, whether a developer reproduces it locally, cost, and
   the observed target or invocation.
9. Owning Magus test target, final affected-CI route, and complementary coverage.

Hand the run to `magus-run`. This skill chooses the proof; it never bypasses
Magus with raw language test commands.

## Evidence gate for delegated work

Do not label a test unit, integration, or end-to-end until the behavior and at
least one system boundary are named. If a selected target, reference result, or
runtime fact is unavailable, the recommendation is **provisional**. Name the
missing evidence and one concrete next action; do not fill the gap with a
guess.

Cite a real-boundary test and target before claiming it protects a fake.
Recommend added coverage only for a named failure the existing tests miss.

### Preservation gate

Before proposing a seam, interface, or widened substitute point, identify the
existing concrete collaborator or test setup that was considered. If it
can falsify the contract at the selected tier, preserve it and state:
**do not add or widen `<seam/interface>`; test through `<existing boundary>`**.
Only recommend a new or wider seam when the shipped boundary has an
independent reason to exist; a test double alone is not that reason.

### Execution-policy gate

Record the actual prerequisites and cost before suggesting a run scope. A
model may suggest an explicit target, opt-in path, or broader gate, but only with
that evidence behind it. It may not present a policy choice as settled, assume
credentials are available, or create/modify external configuration to make a test
run.

### Decision procedure

```text
Can owned local state alone falsify the observable contract?
  yes -> unit
  no  -> Does the contract require collaboration of owned components or a
         durable local/binding boundary?
           yes -> integration
           no  -> Does it depend on real dispatch, process/runtime behavior,
                  scheduling, persistence, or a user-visible workflow?
                    yes -> end-to-end
                    no  -> provisional: gather the missing boundary evidence
```

The tiers are not a speed ranking. Move outward only when the inner boundary
cannot produce the failure the contract describes.

### Common false confidence

| Shape | Why it misleads | Better proof |
| --- | --- | --- |
| Mock asserts a call count | proves a call pattern the test chose, not the result a caller receives | assert the complete result; cover the real call path at integration scope |
| Snapshot hides volatile data | can bless a change without saying which values matter | normalize only what legitimately varies and assert the remaining structure |
| Fake service mirrors shipped logic | duplicates the system under test and drifts | use the real local component or add a named contract/integration test |
| E2E checks only success | proves the workflow exited, not that it produced the required state | assert the full observable result and durable effects |

### Fill-in report

```text
Behavior:
  trigger -> observable result/state -> side effects

Evidence:
  selected target / project:
  graph and source evidence:
  unknown or unavailable evidence, and next action:

Boundary:
  unit | integration | end-to-end
  reason this boundary can falsify the contract:

Case:
  existing case path and name, missing assertion or reason for a new case:
  trigger/precondition -> complete observable result/state -> visible side effects:
  volatile invariants asserted separately:

Preservation:
  existing boundary considered:
  do not add or widen <seam/interface>; test through <existing boundary>
  or independent production reason to introduce/widen it:

Collaborators:
  <name> -> real|fake|stub -> reason -> named contract test / target

Assertions:
  complete normalized result/state:
  volatile invariant asserted separately:

Execution and gaps:
  prerequisites / local setup / cost:
  observed target or invocation -> recommended run scope (user decides):
  owning test target -> affected CI
  complementary coverage / residual risk:
```
````

