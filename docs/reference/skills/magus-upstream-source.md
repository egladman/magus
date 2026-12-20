---
title: magus-upstream-source
generated_from: internal/agent/skills/magus-upstream-source/SKILL.md
description: "Last resort: read magus's OWN source code at the exact commit of the magus binary in use, to trace behavior its docs cannot explain."
tags: [agents, skills, magus-upstream-source]
---

# magus-upstream-source

Last resort: read magus's OWN source code at the exact commit of the magus binary in use, to trace behavior its docs cannot explain. Use only with a reproduction in hand, after magus crashed with a Go panic or after magus-upstream-docs could not reconcile the docs with what the binary does. Do NOT use to read THIS workspace's code (magus-query), to learn how to use magus (magus-upstream-docs), or before ruling out the workspace as the cause.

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
| `skill-content` | `0125d43435cf` |
| `skill-variant` | `short` |

The `skill-content` digest covers the source of this skill and its reference.

## SKILL.md

```sh
magus agent install --tar | tar -xO -f - magus-upstream-source/SKILL.md
```

````markdown
# magus source at your build

Last resort; assume workspace wrong before magus.

Read magus source only when both hold:

- magus crashed (Go panic, trace), or magus-upstream-docs could not reconcile docs with binary.
- Reproduction: one command, output showing problem.

[Details](reference.md#reading-maguss-own-source-at-your-build)

## Pin source to binary

```sh
magus version -o json
```

Read `commit`, `dirty`, `repository`; use full `commit`.
Stop when `dirty` true or `commit` is `unknown`: source unfetchable; say so, use reproduction alone.
Never read main or latest release: other version explains behavior binary lacks.

[Details](reference.md#pin-the-source-to-the-binary)

## Fetch outside workspace

One clone per commit, in user cache.
Never clone into workspace: VCS status and graph pick it up.

```sh
dir="${XDG_CACHE_HOME:-$HOME/.cache}/magus-upstream/<commit>"
git init -q "$dir"
git -C "$dir" remote add origin <repository>
git -C "$dir" fetch --depth 1 origin <commit>
git -C "$dir" checkout -q FETCH_HEAD
```

Reuse directory when it exists.
`couldn't find remote ref` -> commit never pushed -> stop, as dirty.

[Details](reference.md#fetch-it-outside-the-workspace)

## Read, never change

Every command: `--root "$dir"` before verb.

- `magus --root "$dir" query "<terms>"`: doc sections, spells, targets, Buzz functions; no build step.
- `magus --root "$dir" refs --text "<pattern>"`: searches files.
- `magus --root "$dir" refs <symbol>`: needs symbol index -> run `magus graph build` with same `--root` once.
- When refs still answers "unknown, not absent" -> `refs --text`.
- Read files with ordinary tools.

Never run targets in clone, build, test or edit it; reading suffices.

[Details](reference.md#read-it-without-changing-it)

## Report

Cite each claim: `<repository>/blob/<commit>/<path>#L<line>`.
Conclude one:

- Workspace does X, code requires Y -> fix workspace; usual.
- magus defect -> give reproduction, code path.

Never patch clone around defect.
Never file issue or post anything.
Hand finding to person.

[Details](reference.md#report-what-the-code-says)
````

## reference.md

```sh
magus agent install --tar | tar -xO -f - magus-upstream-source/reference.md
```

````markdown
# magus-upstream-source reference

## Contents

- Reading magus's own source at your build
- Pin the source to the binary
- Fetch it outside the workspace
- Read it without changing it
- Report what the code says

## Reading magus's own source at your build

This is a last resort. Assume the workspace is wrong before you assume magus is:
most behavior that looks like a magus bug is a magusfile, a config key or an
input that magus rejects as documented. Reading magus's code is how you find
the line that rejects it, not a hunt for upstream defects.

Read magus's source only when both hold:

- magus crashed (a Go panic and trace), or the magus-upstream-docs skill could
  not reconcile the docs with what the binary does.
- You have a reproduction: one command and the output that shows the problem.

## Pin the source to the binary

```sh
magus version -o json
```

Read `commit`, `dirty` and `repository`. Use the full `commit`: a forge
refuses a shallow fetch by an abbreviated revision.

Stop when `dirty` is true or `commit` is `unknown`. That build's source exists
nowhere you can fetch, so say so and work from the reproduction alone.

Never read main or the latest release instead. Another version explains
behavior your binary lacks, and it reads as authoritative while doing
it.

## Fetch it outside the workspace

Keep one clone per commit in the user cache. Never clone into the workspace:
it would show up in the workspace's VCS status and in its knowledge graph.

```sh
dir="${XDG_CACHE_HOME:-$HOME/.cache}/magus-upstream/<commit>"
git init -q "$dir"
git -C "$dir" remote add origin <repository>
git -C "$dir" fetch --depth 1 origin <commit>
git -C "$dir" checkout -q FETCH_HEAD
```

Reuse the directory when it already exists. `couldn't find remote ref` means the
commit was never pushed: a local build of an unpublished commit, whose
source lives only on the machine that built it. Stop, as for a dirty build.

## Read it without changing it

Point every command at the clone with `--root "$dir"`, placed before the verb.

- `magus --root "$dir" query "<terms>"` finds doc sections, spells, targets and
  Buzz functions. It needs no build step.
- `magus --root "$dir" refs --text "<pattern>"` searches the clone's files.
- `magus --root "$dir" refs <symbol>` needs a symbol index. Run
  `magus graph build` with the same `--root` once. It runs each
  language's indexer, so it needs that language's toolchain. When refs
  still answers "unknown, not absent", use `refs --text`.
- Read files with your ordinary file tools.

Never run targets in the clone, build it, test it or edit it. Each of
those executes upstream code on your machine for no gain. The question is
what the code says, and reading answers it.

## Report what the code says

Cite each claim as `<repository>/blob/<commit>/<path>#L<line>`.

Conclude one of two things:

- The workspace does X and the code requires Y. Fix the workspace. This is the usual result.
- magus has a defect. Give the reproduction and the code path that produces it.

Never patch the clone to work around a defect. Never file an issue or post
anything. Hand the finding to the person: whether and where to report
it is their decision, and the reproduction and citations are what they need to
make it.
````

