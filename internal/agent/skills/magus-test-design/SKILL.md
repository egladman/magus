{{if .Full}}# Designing tests from observable boundaries{{else}}# Test design{{end}}

{{if .Full}}Choose a test boundary from the behavior that must be proved, not from the package,
directory, or test target name. Use this skill when the tier, the real/fake/stub
choice, what the test must assert, or where coverage goes is undecided or
under review.

Do not use it:

- for routine writing of an already-scoped test;{{else}}Choose test boundary from behavior that must be proved, not package, directory, or test target name.
Use when tier, real/fake/stub choice, what test must assert, or coverage placement is undecided or under review.
Do not use:
- routine writing of already-scoped test;{{end}}
- to run or diagnose tests (`{{skill "run"}}` owns that);
{{if .Full}}- to choose a package boundary (`{{skill "architecture-review"}}` owns that). Pair it
  with architecture review only when a refactor deliberately makes code easier to test.{{else}}- to choose package boundary (`{{skill "architecture-review"}}` owns that). Pair with architecture review only when refactor deliberately makes code easier to test.{{end}}

{{if .Full}}This skill observes evidence and recommends. It does not choose the repository's
test policy, enable a service, create credentials, or decide what runs locally, on a
commit, or in host CI.{{else}}Observes evidence, recommends; does not choose test policy, enable service, create credentials, or decide what runs locally, on commit, in host CI.{{end}}

## Find the closest existing case

State the trigger, expected result and visible side effects. Planning runs
the embedded decision for new paths. Reuse that evidence. For research,
supply an indexed source, any known suites and the proposed role below.
Run with `{{tool "client"}}` or pass the quoted script to `{{cmd "buzz"}} -e`.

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
        candidate = refs.keys()[0];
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

fun main(args: [str]) > void !> any {
    final source = "<existing source>";
    final suites = ["<candidate suite>"];
    final renames: {str:str} = {};
    final addingTest = true;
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

Follow `splits` both ways. Repeat with a paired path or another suite from
`{{cmd "refs"}} '<exact symbol id>'`, including external suites and build variants.
Inspect the fixture and assertions. A reference or pair suggests a candidate,
and runtime discovery can find cases with no static callers. Report stale,
partial or unknown results. If the graph lacks the file, check the nearest
indexed parent with `{{skill "architecture-review"}}` and name the gap.

- Same setup and contract already covered? Stop.
- Same trigger with a missing effect? Extend the assertion. For another input
  with the same setup, prefer a row in the existing case.
- Add a separate test only for an independent failure or setup that the existing
  case cannot express clearly. Name the difference.

Find the target with `{{cmd "describe targets"}} -o name`. Check enabled options
with `{{cmd "describe target"}} <target> <project>`. Give a runnable selector and
verify the execution log names the expected case. Zero selected proves nothing.
A tag, filename or target controls selection. Classify the boundary by the
behavior the case actually exercises.

{{if .Full}}## Select the closest boundary that can falsify the contract{{else}}## Closest falsifying boundary{{end}}

{{if .Full}}| Tier | The contract is about | Keep real |
| --- | --- | --- |
| Unit | one owned, deterministic decision | values and local state that establish its invariant; it should not require a live external service, credentials, or ambient environment |
| Integration | a real component/service boundary, binding, or durable effect that must participate to prove the contract | the named collaborators and services, and what each needs to start and sign in |
| End-to-end | a user-visible workflow that depends on real dispatch, runtime or process behavior, a scheduler, durable state, or another boundary lower tiers cannot establish | the in-scope workflow and observable output |{{else}}Tier: contract about; keep real
- Unit: one owned, deterministic decision; values and local state establishing its invariant; no live external service, credentials, or ambient environment
- Integration: real component/service boundary, binding, or durable effect that must participate to prove contract; named collaborators, services, what each needs to start and sign in
- End-to-end: user-visible workflow depending on real dispatch, runtime or process behavior, scheduler, durable state, or other boundary lower tiers cannot establish; in-scope workflow and observable output{{end}}

{{if .Full}}A unit test that reimplements a collaborator falsely reassures. An end-to-end test
that only checks a local branch is slow and repeats a lower tier's check. State what
the test does not prove and where that coverage belongs.{{else}}Unit test reimplementing collaborator: false reassurance.
End-to-end test only checking local branch: slow, repeats lower tier's check.
State what test does not prove, and where that coverage belongs.{{end}}

{{if .Full}}## Make execution conditions visible{{else}}## Execution conditions{{end}}

{{if .Full}}For every recommended test, report the evidence; do not decide policy:
{{else}}Every recommended test: report evidence; do not decide policy:{{end}}
{{if .Full}}- real external services, credentials, login, fixtures, or environment;{{else}}- real external services, credentials, login, fixtures, environment;{{end}}
{{if .Full}}- whether a developer can run it locally from a normal checkout, and the setup it
  needs when they cannot;{{else}}- whether developer can run it locally from normal checkout; setup needed when not;{{end}}
{{if .Full}}- expected cost: time, compute, network, money, or shared-state risk;{{else}}- expected cost: time, compute, network, money, shared-state risk;{{end}}
{{if .Full}}- the declared target or explicit invocation that shows them.{{else}}- declared target or explicit invocation showing them.{{end}}

{{if .Full}}A test that needs a real service, secret, or externally prepared environment is not
a unit test: classify the boundary and state what it needs. Never assume
integration or end-to-end tests are opt-in, scheduled, or excluded from commits or
pull requests. Recommend a run scope from the observed cost and prerequisites; the
user makes the policy choice.{{else}}Test needing real service, secret, or externally prepared environment is not unit test: classify boundary, state what it needs.
Never assume integration or end-to-end tests opt-in, scheduled, or excluded from commits or pull requests.
Recommend run scope from observed cost and prerequisites; user chooses policy.{{end}}

{{if .Full}}## Decide which collaborators are real{{else}}## Which collaborators are real{{end}}

Keep a collaborator real when its behavior is the claim. To check a retry
decision, supply a timeout through a stub or controlled fake. To prove the
client actually retries, observe requests through the real client. A mock
expectation alone cannot establish delivery. Name what each substitute
preserves and what it could hide.

{{if .Full}}Never add an interface only to mock something. It earns its place only when the
shipped boundary is meaningful on its own.

An existing concrete collaborator or test setup may falsify the contract at the
selected tier. Then say so: **do not add or widen `<seam/interface>`; test through
`<existing boundary>`**.{{else}}Never add interface only to mock something; earns place only when shipped boundary meaningful alone.
Existing concrete collaborator or test setup may falsify contract at selected tier -> say so: do not add or widen `<seam/interface>`; test through `<existing boundary>`.{{end}}

{{if .Full}}## Assert what the caller can observe{{else}}## Assert what caller can observe{{end}}

{{if .Full}}Compare the complete normalized result or state: structured output, persisted
state, emitted events, relevant side effects. Do not stop at one field, a success
boolean, or a call count when the contract is richer.

Normalize values that vary between runs at the boundary (temporary paths, timestamps,
unordered traversal, generated IDs), and assert volatile invariants separately.
Never normalize ordering, errors, or state changes the contract includes. Internal
setup fits only a narrow owned unit invariant.{{else}}Compare complete normalized result or state: structured output, persisted state, emitted events, relevant side effects.
Do not stop at one field, success boolean, or call count when contract is richer.
Normalize values varying between runs at boundary (temporary paths, timestamps, unordered traversal, generated IDs); assert volatile invariants separately.
Never normalize ordering, errors, or state changes contract includes.
Internal setup fits only narrow owned unit invariant.{{end}}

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

{{if .Full}}## Deliver the recommendation{{else}}## Deliver{{end}}

{{if .Full}}Report, for each behavior:

1. Observable contract and crossed system boundary.{{else}}Each behavior, report:
1. Observable contract, crossed system boundary.{{end}}
2. Evidence used, including index or runtime gaps.
{{if .Full}}3. Recommended tier and why it can falsify the contract.{{else}}3. Recommended tier, why it can falsify contract.{{end}}
4. Collaborator matrix: `collaborator -> real/fake/stub -> reason -> contract check`.
{{if .Full}}5. What the test asserts in full, after normalizing, and the volatile invariants separately.{{else}}5. What test asserts in full after normalizing; volatile invariants separately.{{end}}
6. Existing case path and name, smallest missing assertion or reason for a separate case in local style.
{{if .Full}}7. Whether an existing boundary suffices, or the independent reason the shipped code
   needs a new or wider one.{{else}}7. Whether existing boundary suffices, or independent reason shipped code needs new or wider one.{{end}}
{{if .Full}}8. How it runs: prerequisites, whether a developer reproduces it locally, cost, and
   the observed target or invocation.{{else}}8. How it runs: prerequisites, whether developer reproduces it locally, cost, observed target or invocation.{{end}}
{{if .Full}}9. Owning Magus test target, final affected-CI route, and complementary coverage.{{else}}9. Owning Magus test target, final affected-CI route, complementary coverage.{{end}}

{{if .Full}}Hand the run to `{{skill "run"}}`. This skill chooses the proof; it never bypasses
Magus with raw language test commands.{{else}}Run -> `{{skill "run"}}`. Skill chooses proof; never bypasses Magus with raw language test commands.{{end}}{{if .Full}}

## Evidence gate for delegated work

Do not label a test unit, integration, or end-to-end until the behavior and at
least one system boundary are named. If a selected target, reference result, or
runtime fact is unavailable, the recommendation is **provisional**. Name the
missing evidence and one concrete next action; do not fill the gap with a
guess.{{end}}{{if .Full}}

Cite a real-boundary test and target before claiming it protects a fake.
Recommend added coverage only for a named failure the existing tests miss.{{end}}{{if .Full}}

### Preservation gate

Before proposing a seam, interface, or widened substitute point, identify the
existing concrete collaborator or test setup that was considered. If it
can falsify the contract at the selected tier, preserve it and state:
**do not add or widen `<seam/interface>`; test through `<existing boundary>`**.
Only recommend a new or wider seam when the shipped boundary has an
independent reason to exist; a test double alone is not that reason.{{end}}{{if .Full}}

### Execution-policy gate

Record the actual prerequisites and cost before suggesting a run scope. A
model may suggest an explicit target, opt-in path, or broader gate, but only with
that evidence behind it. It may not present a policy choice as settled, assume
credentials are available, or create/modify external configuration to make a test
run.{{end}}{{if .Full}}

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
```{{end}}{{if .Full}}

The tiers are not a speed ranking. Move outward only when the inner boundary
cannot produce the failure the contract describes.{{end}}{{if .Full}}

### Common false confidence{{end}}{{if .Full}}

| Shape | Why it misleads | Better proof |
| --- | --- | --- |
| Mock asserts a call count | proves a call pattern the test chose, not the result a caller receives | assert the complete result; cover the real call path at integration scope |
| Snapshot hides volatile data | can bless a change without saying which values matter | normalize only what legitimately varies and assert the remaining structure |
| Fake service mirrors shipped logic | duplicates the system under test and drifts | use the real local component or add a named contract/integration test |
| E2E checks only success | proves the workflow exited, not that it produced the required state | assert the full observable result and durable effects |{{end}}{{if .Full}}

### Fill-in report{{end}}{{if .Full}}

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
{{end}}
