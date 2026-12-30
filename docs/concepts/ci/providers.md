---
title: CI providers
description: "Teach magus your CI system's job-log structure with a provider spell: fold markers around failures and annotations that surface on a pull request, without magus itself knowing any vendor's syntax."
tags:
  [
    ci,
    ci-provider,
    annotations,
    log-grouping,
    github-actions,
    gitlab,
    spells,
    extension,
    security,
  ]
aliases: [concepts/ci-providers]
---

# CI providers

A CI system renders a job log with structure a plain terminal has no notion of:
foldable sections, and annotations that surface on a pull request rather than in
the log. Every system spells that differently, and several have no syntax for it
at all.

magus emits that structure through a **provider spell**. The binary knows the
generic shape (open a section, close it, raise a notice), and a spell knows one
vendor's syntax. This is the same arrangement as [remote caching](../cache/remote.md):
the extension point is a spell so a provider magus has never heard of is
something you write, not something you wait for.

<!--diagram:ci-providers-->

The dotted line is the one performance-shaped seam: quoting runs over every
replayed line, so the spell declares its command prefixes once and magus does the
matching. Everything else crosses into the spell at most once per failure.

## Wiring one up

A provider is an ordinary spell, selected in your magusfile when the caller asks for it:

```buzz
import "magus";
import "spells/github/actions" as github;

if (os\env("CI_PROVIDER") == "github-actions") {
    magus\ci.provider(github);
}
```

and the workflow asks, in its `env:`:

```yaml
env:
  CI_PROVIDER: github-actions
```

magus ships two: `spells/github/actions` (which also carries the Actions remote
cache provider; one spell per vendor, two contracts) and `spells/gitlab/ci`.

Neither magus nor a shipped provider detects which CI system it runs under. A wired
provider writes its markers wherever it runs, so the same command behaves the same on a
laptop and in a job, and the only thing that differs is what the caller asked for. See
[Told, never guessed](../../design/judgment/told-never-guessed.md).

## What magus does with it

Only two things today, both on failure:

- The failing project's output is wrapped in a section, so a fan-out log stays
  navigable.
- The failure is raised as an error annotation, so it reaches a reviewer without
  anyone opening the log.

Sections request **expanded** for a failure. That is a request, not a guarantee
(see the capability table below), and a provider that cannot honor it leaves the
output inline rather than folding it. A collapsed failure is a failure nobody
sees, which is worse than no fold at all.

## The contract

Every op is optional. A spell implements the verbs its provider supports and
omits the rest; magus treats an undeclared op as "this provider does not do
that", which is the normal case rather than an error.

| Op                                                                            | Returns | Called                   |
| ----------------------------------------------------------------------------- | ------- | ------------------------ |
| `enabled()`                                                                   | bool    | once per run, cached     |
| `group_start({id, title, collapsed})`                                         | bool    | once per failing project |
| `group_end({id})`                                                             | bool    | once per failing project |
| `annotate({level, message, title, code, file, line, end_line, col, end_col})` | bool    | once per failure         |
| `quote_prefixes()`                                                            | [str]   | once per run, cached     |
| `quote_substrings()`                                                          | [str]   | once per run, cached     |

magus reads both lists once so it can quote every line of a failing build's
output without calling the spell for each line.

### Why the arguments look the way they do

The vocabulary is the **union** of what real systems need, not the intersection;
the intersection is nearly empty:

| System                  | Section open                       | Section close             | Collapse           | Annotations                                            |
| ----------------------- | ---------------------------------- | ------------------------- | ------------------ | ------------------------------------------------------ |
| GitHub Actions          | `::group::TITLE`                   | `::endgroup::`            | always collapsed   | `::error/warning/notice::` with file, line, col, title |
| GitLab CI               | `section_start:<unix>:<id>`        | `section_end:<unix>:<id>` | `[collapsed=true]` | none in-log (report artifacts)                         |
| Azure Pipelines         | `##[group]TITLE`                   | `##[endgroup]`            | -                  | `##vso[task.logissue ...]` with a `code` field         |
| Buildkite               | `--- TITLE` / `+++` / `~~~`        | none (implicit)           | three modes        | out-of-band: `buildkite-agent annotate`                |
| TeamCity                | `##teamcity[blockOpened name=...]` | `blockClosed name=...`    | -                  | `message status='ERROR'`                               |
| AWS CodeBuild, CircleCI | none                               | none                      | -                  | none                                                   |

Hence: a section carries an `id` distinct from its `title`, because GitLab and
TeamCity key sections by name while GitHub and Azure use only a title.
`group_end` may legitimately do nothing, because Buildkite has no end marker: a
new section closes the previous one. Annotations carry a source location and a
`code`, because every system that supports annotations at all supports those, and
`code` is where magus's `MGSxxxx` diagnostics belong. And nothing assumes the
output is a stream, because Buildkite raises annotations by running a binary.

`id` is opaque. magus passes something readable, such as a project path, and does
**not** normalize the character set: what is legal differs per system, and
encoding one system's rule into the shared contract would put that system back
into the layer that is supposed to name nobody. GitLab's spell folds the id with
`strings\kebabCase` because GitLab rejects slashes; that rule lives in the spell
that needs it.

## Security

A provider spell is third-party code running in your magus process, and the
values magus hands it are influenced by whatever your build printed. Read this
before writing or adopting one.

> [!WARNING]
> `message` and `title` are **untrusted**. They carry a failing process's own
> output, so their content is whatever some test, compiler, or transitive
> dependency chose to print. Never interpolate them into a shell command, a URL,
> or anywhere else their content becomes syntax. A dependency that printed a
> payload would otherwise be executing it on every machine that builds the
> project.

What magus guarantees at the boundary:

- **Bounded.** Messages are truncated (with the cut marked) and short fields
  clamped, so a process that printed megabytes cannot make a spell's string
  handling a denial-of-service vector.
- **De-fanged.** Control characters are stripped before a value reaches a spell,
  keeping tab and newline. A message cannot smuggle escape sequences that
  re-take control of a terminal when echoed.
- **Time-bounded.** Every op runs under a short deadline. A spell that blocks on
  a network call costs one timeout, not the build.
- **Bounded command markers.** magus limits the count and length of entries
  in both lists and drops empty entries.

What magus does **not** guarantee: a spell has every host module,
including `proc\exec` and `http`. Loading a spell is trusting it, exactly as with a
[remote cache provider](../cache/remote.md). Spells are not individually sandboxed;
they run with the magus process's privileges, constrained only by the
process-wide [sandbox](../sandbox.md) policy where that applies. If your build
output can contain secrets, a hostile provider spell could exfiltrate them.

### Replayed output is quoted

A test can print a command that forges an annotation or closes a group.
Providers can declare two kinds of command markers to protect replayed logs.

- `quote_substrings` lists markers that work anywhere on a line. magus replaces
  each match with a space. GitHub Actions recognizes `##[` even after other text.
- `quote_prefixes` lists markers that work at the start of a line after
  whitespace. magus drops the first character until no prefix matches.
  GitHub Actions uses `::` here, so `foo::bar` stays readable.

If either lookup fails, magus withholds that output and retries on the next call.

## One exception: concurrency

magus caps build concurrency on GitHub-hosted runners, which report their host's
CPU count while giving the job a slice of it. That check lives in Go
(`internal/cache/defaults.go`) rather than in the GitHub spell, and it is the only
place magus names a CI system outside a spell.

The reason is ordering, not preference: the concurrency limiter is built before
the magusfile is evaluated, so no provider spell is loaded in time to answer.
Anything a spell _can_ answer, a spell does.

## Writing a provider

> The shared spell contract, and the cache and secret provider variants alongside this
> one, are in [Writing a spell](../../guides/authoring-spells.md).

Start from `libs/spell/gitlab/ci/spell.buzz`; it is the shorter of the two and
exercises the parts of the contract GitHub does not (an id distinct from the
title, a timestamp per marker, collapse as a flag, and no annotation support at
all).

Reach for the host modules rather than reimplementing them: `strings\kebabCase`
folds an id, `os\env` reads the runner environment, `std\print` writes a marker.
Method names are `camelCase` even where the [module reference](../../reference/buzz/index.md)
declares them otherwise, and namespace access is a backslash.

Do not make `enabled()` detect the CI system. It answers whether the provider has
what it was configured with, and most providers need no `enabled()` at all: the
magusfile wires them only when the caller asks.
