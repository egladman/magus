---
title: magus-buzz-from-shell
generated_from: internal/agent/skills/magus-buzz-from-shell/SKILL.md
description: "Rewrite a shell script as idiomatic Buzz."
tags: [agents, skills, magus-buzz-from-shell]
---

# magus-buzz-from-shell

Rewrite a shell script as idiomatic Buzz. Use before porting a .sh file or replacing external processes with Buzz host modules. For syntax, use magus-buzz-lang.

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
| `skill-content` | `92004e97f39f` |
| `skill-variant` | `short` |

The `skill-content` digest covers the source of this skill and its reference.

## SKILL.md

```sh
magus agent install --tar | tar -xO -f - magus-buzz-from-shell/SKILL.md
```

````markdown
# Rewriting shell as Buzz

Port what script DOES, never its lines.
Use the host modules for HTTP and structured data.
`proc\exec` only for real external program script exists to run.
Syntax: magus-buzz-lang; load it first.

[Details](reference.md#rewriting-shell-as-buzz)

## The rewrite, in order

1. List what script reads, writes, prints. Ignore how.
2. Decide: target, `magus buzz` script, or still shell (next section).
3. Map each tool -> module (idiom table). Tool with no row: usually list or string method.
4. Delete scaffolding tools needed: temp files between them, traps cleaning them, `[ -f ]` before read that raises anyway, `die` helpers, `set -euo pipefail`.
5. `flags\parse` for arguments; each step named function.
6. `test` block per pure function -> `magus buzz --check` -> `magus buzz -t` -> real run.
7. Prove port: run old and new on same input, diff what each wrote. Done when outputs match, not when it checks.

[Details](reference.md#the-rewrite-in-order)

## Target, script, or still shell

Two questions: same inputs twice -> same files written? Other work reads what it writes? Both yes -> target (cached, sandboxed, affected-tracked, ordered by `ctx.needs`).

- generates files build/test/doc reads: target, declare with `ctx.writesFiles`
- verifies or gates (`--check`, lint, drift): target `ci` needs
- runs one project's toolchain: target, or spell op when every project of that type needs it
- acts on machine or repo state (worktrees, branches, download on demand, report): `magus buzz` script + `flags\parse`
- runs where magus absent (container image, before install): still shell, kept small
- exercises shell itself (completion checks, terminal recording): still shell
Most common miss: script writing generated file. Reruns from scratch; nothing notices when stale.

```buzz
import "magus";
import "proc";

export fun generate(ctx: magus\Context, args: [str]) > void !> any {
    ctx.writesFiles(["gen/api.md"]);
    proc\exec("node", args: ["tools/gen-api.mjs", "--write", "."]);
}
```

`proc\exec` right here: generator IS external program. Everything around it: module calls.

[Details](reference.md#target-script-or-still-shell)

## Idiom table

Signatures: `magus describe module <name>`. Check before assuming arguments.

shell: Buzz

- `set -euo pipefail`, `|| exit 1`: nothing; host call raises; declare `!> any`
- `echo "msg" >&2; exit 1`: `throw "msg";`
- `trap 'rm -rf "$TMP"' EXIT`: usually nothing; keep data in memory
- `curl -fsSL --retry 5 URL`: `http\get(url, opts: http\Options{ fail = true }, retry: http\Retry{ attempts = 5 })`
- `curl -o file URL`: `http\download(url, dest: file)`
- JSON and YAML: `json\parse`, `yaml\parse`, then index; `json\stringify`
- `grep PAT file`, `grep -c`: `fs\readLines(file).filter(...)`, `.len()`
- `sed 's/a/b/g'`: `text.replace("a", with: "b")`
- `cut -d: -f2`, `awk '{print $2}'`: `line.split(":")[1]`, `strings\fields(line)[1]`
- `wc -l`, `sort`, `uniq`, `head -n`: `.len()`, `.sort(fn)`, map as set, `.sub(0, len: n)`
- `KEY=value` file: `env\parseDotenv(fs\readFile(file))`
- `sha256sum`, `shasum -a 256`: `crypto\sha256File(path)`
- `tar xzf a.tgz --strip-components=1 -C d`: `archive\uncompress(src, dest: d, opts: archive\Options{ strip = 1 })`
- `tar czf`, `zip`: `archive\compress(src, dest: "a.tar.gz")`
- `find . -name '*.md'`, `dir/*/`: `fs\glob("**/*.md")`; `fs\walk` to prune while walking
- `[ -f ]`, `[ -d ]`, `[ -e ]`: `fs\isFile`, `fs\isDir`, `fs\exists`; often not needed
- `command -v tool`: `proc\which(tool)`, raises when absent
- `mkdir -p`, `rm -rf`, `cp -R`, `mv`: `fs\mkdirAll`, `fs\removeAll`, `fs\copyDir`, `fs\rename`
- `cat > f <<EOF`: `fs\writeFile`, or `template\render` for generated file
- `${VAR:?}`, `${VAR:-x}`: `env\require("VAR")`, `env\getOr("VAR", def: "x")`
- `VAR=x cmd`: `os\withEnv({"VAR": "x"}, callback: ...)`
- `"${1:?usage}"`, `getopts`: `flags\parse(args, switches: [...], valued: [...])`
- `until cmd; do sleep 2; done`: `os\retry(5, fn: ...)`, or `http\Retry` for HTTP
- `git ...`: `vcs\status`, `vcs\ref`, `vcs\commit`, `vcs\history`, `vcs\changedFiles`; `vcs\cmd` for rest
- `( cd d && tool )`: `proc\exec("tool", args: [...], dir: d)`
- `a | b` across two real tools: `proc\exec("b", opts: proc\ExecOptions{ stdin = first.stdout })`
- Magus queries: `magus\describe.<noun>`, `magus\graph().query`, `magus\graph().refs`: typed records
- `magus run t p`: `ctx.needs(t)` inside target; `magus\run([...])` in script

[Details](reference.md#idiom-table)

## Pairs

Shell as usually written, then Buzz. Every Buzz block checks.

### Failure and exit codes

```sh
set -euo pipefail
[ -f "$1" ] || { echo "pin: $1 missing" >&2; exit 1; }
pinned=$(cut -d' ' -f1 "$1")
```

```buzz
import "std";
import "fs";

fun main(args: [str]) > void !> any {
    if (args.len() != 1) {
        throw "usage: pin <file>";
    }
    final pinned = fs\readFile(args[0]).split(" ")[0];
    std\print(pinned);
}
```

`fs\readFile` raises naming path; `[ -f ]` guard adds nothing. `throw` ends run non-zero, message on stderr. Check condition only when your message says more than raised one.

### HTTP, JSON and temp files

```sh
TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT
curl -fsSL --retry 5 --retry-all-errors --retry-delay 2 "$API&offset=$o" -o "$TMP/page.json"
```

```buzz
import "http";
import "encoding/json";

fun fetchPage(api: str, offset: int) > [any] !> any {
    final res = http\get("{api}&offset={offset}&length=100",
        opts: http\Options{ fail = true },
        retry: http\Retry{ attempts = 5, delayMs = 2000.0, allErrors = true });
    final rows: [any] = json\parse(res.body)["rows"];
    if (rows.len() != 100) {
        throw "page at offset {offset} returned {rows.len()} rows, not 100";
    }
    return rows;
}
```

Parse the response body in memory and validate the row count before returning. Without a
`retry` argument the request runs once. [Temporary directories](reference.md#a-temp-directory-that-must-exist)

### Digests, counts and key=value files

```sh
rows=$(wc -l <"$OUT" | tr -d ' ')
sum=$(sha256sum "$OUT" 2>/dev/null | cut -d' ' -f1 || shasum -a 256 "$OUT" | cut -d' ' -f1)
SHA="$(grep '^upstream_sha=' versions.lock | cut -d= -f2)"
```

```buzz
import "std";
import "fs";
import "crypto";
import "env";

fun main(args: [str]) > void !> any {
    final rows = fs\readLines("verified.jsonl").len();
    final sum = crypto\sha256File("verified.jsonl");
    final sha = env\parseDotenv(fs\readFile("versions.lock"))["upstream_sha"];
    if (sha == null) {
        throw "versions.lock has no upstream_sha";
    }
    std\print("{rows} rows, sha256 {sum}, upstream {sha!}");
}
```

`sha256sum`-or-`shasum` fallback: portability workaround for tool; module needs none.

### Globs, find and directory loops

```sh
for appdir in "$REPO"/apps/*/; do
    app="$(basename "$appdir")"
done
find . -name '*.md' -not -path './node_modules/*'
```

```buzz
import "std";
import "fs";
import "path";

fun main(args: [str]) > void !> any {
    foreach (p in fs\glob("apps/*")) {
        if (fs\isDir(p.value)) {
            std\print(fs\basename(p.value));
        }
    }
    foreach (p in fs\glob("**/*.md")) {
        if (!path\matches("node_modules/**", path: p.value)) {
            std\print(p.value);
        }
    }
}
```

`fs\glob` yields `Path`; read `.value`. No match: empty list, never literal pattern.

### Editing a file in place

```sh
sed -i '' "s|$pattern|$replacement|g" "$file"
```

```buzz
import "fs";

fun replaceIn(file: str, pattern: str, replacement: str) > void !> any {
    final source = fs\readFile(file);
    if (source.indexOf(pattern) == null) {
        throw "{file}: pattern not found: {pattern}";
    }
    fs\writeFile(file, content: source.replace(pattern, with: replacement));
}
```

`sed` exits 0 when pattern matches nothing: edit silently no-ops once source moves. Buzz edit fails loudly; no regex escaping; same on GNU and BSD.

### Heredocs that generate a file

```sh
cat > "$dir/magusfile.buzz" <<EOF
import "spells/$spell";
magus\\project({"spells": [$spell]});
EOF
```

```buzz
import "fs";
import "template";

final PROJECT = `import "spells/{{spell}}";
magus\project({"spells": [{{spell}}]});
`;

fun writeProject(dir: str, spell: str) > void !> any {
    fs\writeFile(fs\join(dir, name: "magusfile.buzz"), content: template\render(PROJECT, data: {"spell": spell}));
}
```

Mustache in backtick string: double-quoted `{name}` interpolates. Template keeps generated text one readable block; `echo`/`printf` runs hide it.

### Environment and arguments

```sh
WT="$(cd "${1:?usage: check.sh <worktree>}" && pwd)"
TOKEN="${GITHUB_TOKEN:?}"
LEVEL="${LOG_LEVEL:-info}"
MAGUS_X=0 some-tool
```

```buzz
import "std";
import "env";
import "os";
import "path";
import "proc";
import "flags";

final USAGE = "usage: magus buzz check.buzz -- [--dry-run] <worktree>";

fun main(args: [str]) > void !> any {
    final parsed = flags\parse(args, switches: ["--dry-run"], valued: ["--level"]);
    if (parsed.unknown.len() > 0 or parsed.positionals.len() != 1) {
        throw USAGE;
    }
    final worktree = path\abs(parsed.positionals[0]);
    final token = env\require("GITHUB_TOKEN");
    final level = parsed.values["--level"] ?? env\getOr("LOG_LEVEL", def: "info");
    std\print("{worktree} {level} token={token.len() > 0}");
    os\withEnv({"MAGUS_X": "0"}, callback: fun () > void !> any {
        proc\exec("some-tool");
    });
}
```

`flags\parse` returns undeclared arguments in `unknown`; refuse them. `os\withEnv` sets variable for processes callback starts, never script itself.

### Version control

```sh
branch=$(git rev-parse --abbrev-ref HEAD)
[ -z "$(git status --porcelain)" ] || { echo dirty >&2; exit 1; }
git -C "$REPO" checkout -q --detach "$SHA"
```

```buzz
import "std";
import "vcs";

fun main(args: [str]) > void !> any {
    final branch = vcs\ref().value ?? "(detached)";
    final status = vcs\status();
    if (status.error -> failed) { throw failed.message; }
    if (!status.value!.clean) {
        throw "the working tree has uncommitted changes";
    }
    final moved = vcs\cmd(["checkout", "-q", "--detach", args[0]], opts: vcs\CommandOptions{ dir = "repo" });
    if (moved.error -> failed) { throw failed.message; }
    std\print("left {branch}; head now {vcs\commit().value!.short}");
}
```

`proc\exec("git", ...)` refused: VCS binaries run through `vcs\cmd` (held to the lease). Prefer typed members (also hg, sl, jj); `vcs\cmd` only when no member answers.

Real tool, pipes between tools, asking magus, whole rewrite: [reference.md](reference.md).

[Details](reference.md#pairs)

## Anti-patterns

Each WRONG block checks and runs; only review catches it.

Shelling out to what module does: depends on installed binary, its flags (GNU or BSD), parsing its text.

```buzz
import "proc";

fun wrongDigest(file: str) > str !> any {
    return proc\exec("sha256sum", args: [file], opts: proc\ExecOptions{ quiet = true }).stdout.split(" ")[0];
}
```

```buzz
import "crypto";

fun digest(file: str) > str !> any {
    return crypto\sha256File(file);
}
```

Building command line from strings: `proc\shell` or `sh -c` with interpolated values brings back quoting, word splitting, injection. Path with space breaks it.

```buzz
import "proc";

fun wrongUnpack(src: str, dest: str) > void !> any {
    proc\exec("sh", args: ["-c", "tar xzf {src} -C {dest} --strip-components=1"]);
}
```

```buzz
import "archive";

fun unpack(src: str, dest: str) > void !> any {
    archive\uncompress(src, dest: dest, opts: archive\Options{ strip = 1 });
}
```

Ignoring typed result: `allowFailure` hands decision to you; dropping result turns failure into success.

```buzz
import "proc";

fun wrongLint() > void !> any {
    proc\exec("eslint", args: ["."], opts: proc\ExecOptions{ allowFailure = true });
}
```

```buzz
import "proc";

fun lint() > bool !> any {
    final res = proc\exec("eslint", args: ["."], opts: proc\ExecOptions{ allowFailure = true, quiet = true });
    if (!res.ok and res.code != 1) {
        throw "eslint crashed (exit {res.code}): {res.stderr}";
    }
    return res.ok;
}
```

Omit `allowFailure` unless next line reads `.ok` or `.code`.

Parsing text typed member returns: splitting `magus\cmd(...).stdout` or `vcs\cmd(["status", "--porcelain"]).stdout` re-derives record magus built; breaks when format changes.

```buzz
import "vcs";

fun wrongDirty() > bool !> any {
    return vcs\cmd(["status", "--porcelain"], opts: vcs\CommandOptions{ quiet = true }).value!.stdout.trim() != "";
}
```

```buzz
import "result";
import "vcs";

fun dirty() > result\Result::<bool> {
    return vcs\isDirty();
}
```

Porting scaffolding: delete, never translate:

- `die` helper: `throw`
- existence check before read: read raises
- temp file passing data tool -> tool, and trap cleaning it
- retry loop with `sleep`: `http\Retry` or `os\retry`
- `command -v` choosing between two tools doing same thing
- globals set in one function, read in another: return value

Generator kept as script: writes files other work reads -> target. Otherwise never cached, never drift-checked, never rerun on input change.

[Details](reference.md#anti-patterns)

## Verify the port

```sh
magus buzz --check new.buzz
magus buzz -t new.buzz
magus buzz new.buzz -- <args>
```

Then run old and new on same input, diff what each wrote. Target: `magus run <target> <project>`, then again to show cache hit. Delete `.sh` in same commit adding replacement; no caller keeps running old one.

[Details](reference.md#verify-the-port)
````

## reference.md

```sh
magus agent install --tar | tar -xO -f - magus-buzz-from-shell/reference.md
```

````markdown
# magus-buzz-from-shell reference

The longer examples behind the magus-buzz-from-shell skill. Every Buzz block checks as written.

## Contents

- A temp directory that must exist
- Running a real tool, and pipes between tools
- Asking magus
- A whole rewrite
- Rewriting shell as Buzz
- The rewrite, in order
- Target, script, or still shell
- Idiom table
- Pairs
- Anti-patterns
- Verify the port

## A temp directory that must exist

Most temp files in a shell script exist only to pass data between tools, and go once the
data stays in memory. When a tool really needs a directory, remove it on both paths:

```buzz
import "fs";
import "archive";

fun unpackInto(tarball: str, dest: str) > void !> any {
    final work = fs\tempDir("unpack-");
    try {
        archive\uncompress(tarball, dest: work, opts: archive\Options{ strip = 1 });
        fs\copyDir(fs\join(work, name: "bin"), dst: dest);
    } catch (err: any) {
        fs\removeAll(work);
        throw err;
    }
    fs\removeAll(work);
}
```

## Running a real tool, and pipes between tools

```sh
( cd "$wt/packages/http" && node --test )
node gen.mjs | prettier --stdin-filepath out.md > out.md
```

```buzz
import "fs";
import "proc";

fun main(args: [str]) > void !> any {
    proc\exec("node", args: ["--test"], dir: "packages/http");
    final generated = proc\exec("node", args: ["gen.mjs"], opts: proc\ExecOptions{ quiet = true });
    final pretty = proc\exec("prettier", args: ["--stdin-filepath", "out.md"],
        opts: proc\ExecOptions{ stdin = generated.stdout, quiet = true });
    fs\writeFile("out.md", content: pretty.stdout);
}
```

This is where `proc\exec` belongs: `node` and `prettier` are the programs the script
exists to run. It takes an argument list, never a command line, so nothing needs quoting.
It raises on a non-zero exit.

## Asking magus

```sh
./magus describe file go.mod -o 'template={{(index .files 0).role}}'
./magus run generate docs
```

```buzz
import "std";
import "magus";

fun main(args: [str]) > void !> any {
    final report: magus\FileReport = magus\describe.file(["go.mod"]);
    std\print(report.files[0].role);
    magus\run(["generate", "docs"]);
}
```

The Buzz checker catches a misspelled record field.

## A whole rewrite

A dataset fetch script, 50 lines of bash: `mktemp` and a trap, five `curl` calls into
page files, a length check per page, a merge, sort and field selection,
`wc -l` to count rows, a `sha256sum`-or-`shasum` fallback, and `cut` to compare against a
pinned digest. It reads one URL and writes one JSONL file, so it stays a script: it runs on
demand and nothing builds from its output.

```buzz
import "std";
import "fs";
import "http";
import "crypto";
import "encoding/json";

final API = "https://datasets-server.huggingface.co/rows?dataset=SWE-bench%2FSWE-bench_Verified&config=default&split=test";

fun fetchPage(offset: int) > [any] !> any {
    final res = http\get("{API}&offset={offset}&length=100",
        opts: http\Options{ fail = true },
        retry: http\Retry{ attempts = 5, delayMs = 2000.0, allErrors = true });
    final rows: [any] = json\parse(res.body)["rows"];
    if (rows.len() != 100) {
        throw "page at offset {offset} returned {rows.len()} rows, not 100";
    }
    return rows;
}

fun main(args: [str]) > void !> any {
    final table = "verified.jsonl";
    final pin = "verified.sha256";
    final byId = mut {<str: str>};
    foreach (offset in [0, 100, 200, 300, 400]) {
        foreach (row in fetchPage(offset)) {
            final record: {str: any} = row["row"];
            final kept = record.cloneMutable();
            kept.remove("hints_text");
            byId["{record["instance_id"]}"] = json\stringify(kept);
        }
    }
    if (byId.len() != 500) {
        throw "expected 500 rows, got {byId.len()}";
    }
    final ids = byId.keys().cloneMutable();
    ids.sort(fun (a: str, b: str) > bool => a < b);
    fs\writeLines(table, lines: ids.map(fun (i: int, id: str) > str => byId[id]!));

    final sum = crypto\sha256File(table);
    std\print("{sum}  {table}");
    if (fs\isFile(pin)) {
        final pinned = fs\readFile(pin).split(" ")[0];
        if (pinned != sum) {
            throw "{table} digest {sum} differs from the pinned {pinned}; the upstream table changed";
        }
    }
}
```

What went: the temp directory, the trap, the row-count pipeline, and the
digest tool fallback. What stayed: the five pages, the two counts, the pinned-digest
comparison. Those are what the script does. Before replacing the shell, run both and
compare the JSONL files byte for byte. Check object key order when the digest covers serialized bytes.

## Rewriting shell as Buzz

A shell script ported line by line into Buzz is worse than the shell it replaced.
Every `curl` and `sed` becomes a `proc\exec` call with a hand-built argument list.
The temp files and traps survive only to feed those tools, and the result still parses text.

Port what the script DOES instead. Name its inputs and outputs, and decide whether it
should be a script at all. Then write each step with the host module that already does it.
`proc\exec` is left for the one real external program the script exists to run.

This skill teaches the rewrite. magus-buzz-lang teaches the syntax; load it first
if you have not written Buzz in this session.

## The rewrite, in order

1. Write down what the script reads, what it writes, and what it prints. Ignore how.
2. Decide where the result belongs: a target, a `magus buzz` script, or still shell.
   The next section decides it.
3. Map each external tool to its module with the idiom table below. A tool with no row is
   usually a list or string method.
4. Delete the scaffolding the tools needed. That means temp files that passed data
   between them and the traps that cleaned those files. It also means `[ -f ]` guards
   before a read that raises anyway, `die` helpers and `set -euo pipefail`.
5. Parse arguments with `flags\parse`, and put each step in a named function.
6. Add a `test` block for each pure function, then `magus buzz --check`,
   `magus buzz -t`, and a real run.
7. Prove the port: run the old script and the new one on the same input and diff what
   each wrote. A port is done when the outputs match, not when it checks.

## Target, script, or still shell

Ask two questions. Does running it twice on the same inputs write the same files?
Does other work read what it writes? Two yeses make it a target. Then magus caches it,
sandboxes it, reruns it only when an input changed, and orders it with `ctx.needs`.

| the script | becomes |
| --- | --- |
| generates files a build, test or doc reads | a target that declares them with `ctx.writesFiles` |
| verifies or gates (`--check`, lint, drift) | a target that `ci` needs |
| runs one project's toolchain (a test runner, a bundler) | a target, or a spell op when every project of that type needs it |
| acts on the machine or repository state: worktrees, branches, a download on demand, a report | a `magus buzz` script with `flags\parse` |
| runs where magus is absent: inside a container image, before magus is installed | still shell, kept small |
| exists to exercise the shell itself: completion checks, a terminal recording | still shell |

A script that writes a generated file is the most common miss. As a script it reruns from
scratch, and nothing notices when the file goes stale.

```buzz
import "magus";
import "proc";

export fun generate(ctx: magus\Context, args: [str]) > void !> any {
    ctx.writesFiles(["gen/api.md"]);
    proc\exec("node", args: ["tools/gen-api.mjs", "--write", "."]);
}
```

Here `proc\exec` is right: the generator IS the external program. Everything around it
(checking the output, writing a file, diffing) is a module call.

## Idiom table

`magus describe module <name>` prints every member with its signature. Check it before
assuming a row's call takes the arguments you expect.

| shell | Buzz |
| --- | --- |
| `set -euo pipefail`, `\|\| exit 1` | nothing: a host call raises; declare `!> any` |
| `echo "msg" >&2; exit 1` | `throw "msg";` |
| `trap 'rm -rf "$TMP"' EXIT` | usually nothing: keep the data in memory |
| `curl -fsSL --retry 5 URL` | `http\get(url, opts: http\Options{ fail = true }, retry: http\Retry{ attempts = 5 })` |
| `curl -o file URL` | `http\download(url, dest: file)` |
| JSON and YAML | `json\parse`, `yaml\parse`, then index; `json\stringify` |
| `grep PAT file`, `grep -c` | `fs\readLines(file).filter(...)`, `.len()` |
| `sed 's/a/b/g'` | `text.replace("a", with: "b")` |
| `cut -d: -f2`, `awk '{print $2}'` | `line.split(":")[1]`, `strings\fields(line)[1]` |
| `wc -l`, `sort`, `uniq`, `head -n` | `.len()`, `.sort(fn)`, a map as a set, `.sub(0, len: n)` |
| `KEY=value` file | `env\parseDotenv(fs\readFile(file))` |
| `sha256sum`, `shasum -a 256` | `crypto\sha256File(path)` |
| `tar xzf a.tgz --strip-components=1 -C d` | `archive\uncompress(src, dest: d, opts: archive\Options{ strip = 1 })` |
| `tar czf`, `zip` | `archive\compress(src, dest: "a.tar.gz")` |
| `find . -name '*.md'`, `dir/*/` | `fs\glob("**/*.md")`; `fs\walk` to prune while walking |
| `[ -f ]`, `[ -d ]`, `[ -e ]` | `fs\isFile`, `fs\isDir`, `fs\exists`, often not needed |
| `command -v tool` | `proc\which(tool)`, which raises when absent |
| `mkdir -p`, `rm -rf`, `cp -R`, `mv` | `fs\mkdirAll`, `fs\removeAll`, `fs\copyDir`, `fs\rename` |
| `cat > f <<EOF` | `fs\writeFile`, or `template\render` for a generated file |
| `${VAR:?}`, `${VAR:-x}` | `env\require("VAR")`, `env\getOr("VAR", def: "x")` |
| `VAR=x cmd` | `os\withEnv({"VAR": "x"}, callback: ...)` |
| `"${1:?usage}"`, `getopts` | `flags\parse(args, switches: [...], valued: [...])` |
| `until cmd; do sleep 2; done` | `os\retry(5, fn: ...)`, or `http\Retry` for HTTP |
| `git ...` | `vcs\status`, `vcs\ref`, `vcs\commit`, `vcs\history`, `vcs\changedFiles`; `vcs\cmd` for the rest |
| `( cd d && tool )` | `proc\exec("tool", args: [...], dir: d)` |
| `a \| b` across two real tools | `proc\exec("b", opts: proc\ExecOptions{ stdin = first.stdout })` |
| Magus queries | `magus\describe.<noun>`, `magus\graph().query`, `magus\graph().refs`: typed records |
| `magus run t p` | `ctx.needs(t)` inside a target; `magus\run([...])` in a script |

## Pairs

Each pair is the shell as it is usually written, then the Buzz it becomes. Every Buzz
block checks as written.

### Failure and exit codes

```sh
set -euo pipefail
[ -f "$1" ] || { echo "pin: $1 missing" >&2; exit 1; }
pinned=$(cut -d' ' -f1 "$1")
```

```buzz
import "std";
import "fs";

fun main(args: [str]) > void !> any {
    if (args.len() != 1) {
        throw "usage: pin <file>";
    }
    final pinned = fs\readFile(args[0]).split(" ")[0];
    std\print(pinned);
}
```

`fs\readFile` raises with the path in its message, so the `[ -f ]` guard has nothing left
to add. `throw` ends the run non-zero with the message on stderr. Check a condition only
when the message you would write says more than the raised one.

### HTTP, JSON and temp files

```sh
TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT
curl -fsSL --retry 5 --retry-all-errors --retry-delay 2 "$API&offset=$o" -o "$TMP/page.json"
```

```buzz
import "http";
import "encoding/json";

fun fetchPage(api: str, offset: int) > [any] !> any {
    final res = http\get("{api}&offset={offset}&length=100",
        opts: http\Options{ fail = true },
        retry: http\Retry{ attempts = 5, delayMs = 2000.0, allErrors = true });
    final rows: [any] = json\parse(res.body)["rows"];
    if (rows.len() != 100) {
        throw "page at offset {offset} returned {rows.len()} rows, not 100";
    }
    return rows;
}
```

Parse the response body in memory and validate the row count before returning. Without a
`retry` argument the request runs once. [Temporary directories](reference.md#a-temp-directory-that-must-exist)

### Digests, counts and key=value files

```sh
rows=$(wc -l <"$OUT" | tr -d ' ')
sum=$(sha256sum "$OUT" 2>/dev/null | cut -d' ' -f1 || shasum -a 256 "$OUT" | cut -d' ' -f1)
SHA="$(grep '^upstream_sha=' versions.lock | cut -d= -f2)"
```

```buzz
import "std";
import "fs";
import "crypto";
import "env";

fun main(args: [str]) > void !> any {
    final rows = fs\readLines("verified.jsonl").len();
    final sum = crypto\sha256File("verified.jsonl");
    final sha = env\parseDotenv(fs\readFile("versions.lock"))["upstream_sha"];
    if (sha == null) {
        throw "versions.lock has no upstream_sha";
    }
    std\print("{rows} rows, sha256 {sum}, upstream {sha!}");
}
```

The `sha256sum`-or-`shasum` fallback is a portability workaround for a tool, and the
module needs none.

### Globs, find and directory loops

```sh
for appdir in "$REPO"/apps/*/; do
    app="$(basename "$appdir")"
done
find . -name '*.md' -not -path './node_modules/*'
```

```buzz
import "std";
import "fs";
import "path";

fun main(args: [str]) > void !> any {
    foreach (p in fs\glob("apps/*")) {
        if (fs\isDir(p.value)) {
            std\print(fs\basename(p.value));
        }
    }
    foreach (p in fs\glob("**/*.md")) {
        if (!path\matches("node_modules/**", path: p.value)) {
            std\print(p.value);
        }
    }
}
```

`fs\glob` yields `Path` objects; read `.value`. A glob with no match is an empty list,
never the literal pattern the shell hands back.

### Editing a file in place

```sh
sed -i '' "s|$pattern|$replacement|g" "$file"
```

```buzz
import "fs";

fun replaceIn(file: str, pattern: str, replacement: str) > void !> any {
    final source = fs\readFile(file);
    if (source.indexOf(pattern) == null) {
        throw "{file}: pattern not found: {pattern}";
    }
    fs\writeFile(file, content: source.replace(pattern, with: replacement));
}
```

`sed` exits 0 when the pattern matches nothing, so the shell edit silently does nothing
once the source moves. The Buzz edit fails loudly. It also needs no regex escaping and
behaves the same on GNU and BSD.

### Heredocs that generate a file

```sh
cat > "$dir/magusfile.buzz" <<EOF
import "spells/$spell";
magus\\project({"spells": [$spell]});
EOF
```

```buzz
import "fs";
import "template";

final PROJECT = `import "spells/{{spell}}";
magus\project({"spells": [{{spell}}]});
`;

fun writeProject(dir: str, spell: str) > void !> any {
    fs\writeFile(fs\join(dir, name: "magusfile.buzz"), content: template\render(PROJECT, data: {"spell": spell}));
}
```

Put Mustache in a backtick string: in a double-quoted string `{name}` interpolates. A
template keeps the generated text readable as one block, where a run of `echo` and
`printf` lines hides it.

### Environment and arguments

```sh
WT="$(cd "${1:?usage: check.sh <worktree>}" && pwd)"
TOKEN="${GITHUB_TOKEN:?}"
LEVEL="${LOG_LEVEL:-info}"
MAGUS_X=0 some-tool
```

```buzz
import "std";
import "env";
import "os";
import "path";
import "proc";
import "flags";

final USAGE = "usage: magus buzz check.buzz -- [--dry-run] <worktree>";

fun main(args: [str]) > void !> any {
    final parsed = flags\parse(args, switches: ["--dry-run"], valued: ["--level"]);
    if (parsed.unknown.len() > 0 or parsed.positionals.len() != 1) {
        throw USAGE;
    }
    final worktree = path\abs(parsed.positionals[0]);
    final token = env\require("GITHUB_TOKEN");
    final level = parsed.values["--level"] ?? env\getOr("LOG_LEVEL", def: "info");
    std\print("{worktree} {level} token={token.len() > 0}");
    os\withEnv({"MAGUS_X": "0"}, callback: fun () > void !> any {
        proc\exec("some-tool");
    });
}
```

`flags\parse` returns every undeclared argument in `unknown` rather than guessing. Refuse
them. `os\withEnv` sets the variable for the processes the callback starts, never for the
script itself.

### Version control

```sh
branch=$(git rev-parse --abbrev-ref HEAD)
[ -z "$(git status --porcelain)" ] || { echo dirty >&2; exit 1; }
git -C "$REPO" checkout -q --detach "$SHA"
```

```buzz
import "std";
import "vcs";

fun main(args: [str]) > void !> any {
    final branch = vcs\ref().value ?? "(detached)";
    final status = vcs\status();
    if (status.error -> failed) { throw failed.message; }
    if (!status.value!.clean) {
        throw "the working tree has uncommitted changes";
    }
    final moved = vcs\cmd(["checkout", "-q", "--detach", args[0]], opts: vcs\CommandOptions{ dir = "repo" });
    if (moved.error -> failed) { throw failed.message; }
    std\print("left {branch}; head now {vcs\commit().value!.short}");
}
```

`proc\exec("git", ...)` is refused: version-control binaries run through `vcs\cmd`,
which holds them to the lease. Prefer the typed members; they also work for hg, sl
and jj. Reach for `vcs\cmd` only when no member answers.

[reference.md](reference.md) has four cases: running the real tool a script exists for;
piping between two tools; asking magus for a typed record; one whole rewrite.

## Anti-patterns

Each WRONG block checks and runs. That is the trouble: nothing flags it but review.

**Shelling out to what a module does.** The call depends on a binary being installed,
on its flags (GNU or BSD), and on parsing its text.

```buzz
import "proc";

fun wrongDigest(file: str) > str !> any {
    return proc\exec("sha256sum", args: [file], opts: proc\ExecOptions{ quiet = true }).stdout.split(" ")[0];
}
```

```buzz
import "crypto";

fun digest(file: str) > str !> any {
    return crypto\sha256File(file);
}
```

**Building a command line from strings.** `proc\shell`, or `sh -c` with interpolated
values, brings back quoting, word splitting and injection. A path with a space breaks it.

```buzz
import "proc";

fun wrongUnpack(src: str, dest: str) > void !> any {
    proc\exec("sh", args: ["-c", "tar xzf {src} -C {dest} --strip-components=1"]);
}
```

```buzz
import "archive";

fun unpack(src: str, dest: str) > void !> any {
    archive\uncompress(src, dest: dest, opts: archive\Options{ strip = 1 });
}
```

**Ignoring a typed result.** `allowFailure` hands the decision to you. Dropping the
result turns a failure into success, which is exactly what `set -e` was preventing.

```buzz
import "proc";

fun wrongLint() > void !> any {
    proc\exec("eslint", args: ["."], opts: proc\ExecOptions{ allowFailure = true });
}
```

```buzz
import "proc";

fun lint() > bool !> any {
    final res = proc\exec("eslint", args: ["."], opts: proc\ExecOptions{ allowFailure = true, quiet = true });
    if (!res.ok and res.code != 1) {
        throw "eslint crashed (exit {res.code}): {res.stderr}";
    }
    return res.ok;
}
```

Omit `allowFailure` unless you read `.ok` or `.code` on the next line.

**Parsing text a typed member returns.** Splitting `magus\cmd(...).stdout` or
`vcs\cmd(["status", "--porcelain"]).stdout` re-derives a record magus already built, and
breaks when the text format changes.

```buzz
import "vcs";

fun wrongDirty() > bool !> any {
    return vcs\cmd(["status", "--porcelain"], opts: vcs\CommandOptions{ quiet = true }).value!.stdout.trim() != "";
}
```

```buzz
import "result";
import "vcs";

fun dirty() > result\Result::<bool> {
    return vcs\isDirty();
}
```

**Porting the scaffolding.** These have no job left in Buzz. Delete them, never
translate them:

- a `die` helper: use `throw`;
- an existence check before a read: the read raises;
- a temp file that passed data from one tool to the next;
- a trap cleaning that temp file;
- a retry loop with `sleep`: use `http\Retry` or `os\retry`;
- `command -v` choosing between two tools that do the same thing;
- globals assigned in one function and read in another: return a value.

**Keeping a generator as a script.** A script that writes files other work reads belongs
in a target. Otherwise its output is never cached, never checked for drift, and never
rerun when its inputs change.

## Verify the port

```sh
magus buzz --check new.buzz
magus buzz -t new.buzz
magus buzz new.buzz -- <args>
```

Then run the old script and the new one on the same input and diff what each wrote. A
target is verified by `magus run <target> <project>`, then once more to show the cache
hit. Delete the `.sh` in the same commit that adds its replacement, so no caller keeps
running the old one.
````

