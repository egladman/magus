# Placement lookup

Use the [test design skill](SKILL.md) to decide what to check. For a
requested lookup, review the Buzz below and pass the quoted program
to `{{cmd "buzz"}} -e '<program>' -- dir:<path>` from the workspace root.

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
rest with `{{cmd "explain"}} file:<path>` and `{{cmd "refs"}} '<symbol id>'`.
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
