---
title: "ADR 0089: names say what, not where"
order: 89
description: A function or method name says what it returns or does and never ends in a dangling preposition. One YAML table lists the refused trailing words with their reasons; namewords judges Go declarations through types, a new Buzz rule judges Buzz declarations through the parser, and each project's analyzers.yaml holds a baseline that only shrinks.
tags: [adr, decision, conventions, naming, lint]
status: draft
date: 2026-12-23
---

# ADR 0089: names say what, not where

## Context

The person's rule, stated 2026-12-23: a function is named for what it returns or
does. A name that ends in a preposition (`entryAt`, `configFrom`, `tokenFor`,
`graphOf`, `convertTo`) says where an argument sits and leaves the reader to
guess the result. That shape comes from JavaScript, where a call reads as a
sentence; Go and Buzz read the result off the name.

Before this record the rule held in two halves:

- Go: `namewords` refused `To`, `For`, `Of` and `From` through a `suffixes` list
  in `.golangci.yml`. `At` was missing, the list had no reasons, and a method was
  exempt only when a standard library interface named it. No baseline existed,
  so a word could not be added while the tree held offenders.
- Buzz: nothing judged a Buzz name against any word list.

A text scan by an earlier row counted 177 Go and 88 Buzz offenders. The real
analyzers, run on 2026-12-23 at `ce5146203`, count 177 Go (every one ends in
`At`; the old four words were already clean where golangci-lint runs) and 209
Buzz declarations. The scan missed generated Buzz, `hack/` and `.github/`
scripts, and over-counted call sites.

| project | Go | Buzz |
| --- | --- | --- |
| `.` | 142 | 129 |
| `libs/spell` | 0 | 44 |
| `docs/guides/integrations/agents` | 0 | 10 |
| `libs/gopherbuzz` | 9 | 3 |
| `libs/proofread` | 8 | 0 |
| `docs` | 0 | 8 |
| `libs/safetyscissors` | 6 | 0 |
| `libs/train` | 0 | 6 |
| `libs/embed` | 5 | 0 |
| `libs/diagram` | 0 | 5 |
| `libs/scipbuzz` | 3 | 0 |
| `libs/termkit` | 2 | 0 |
| `libs/pine` | 0 | 2 |
| `libs/codec`, `libs/conventions` | 1 each | 0 |
| `libs/kustomize`, `libs/ssg` | 0 | 1 each |

## Decision

| item | State |
| --- | --- |
| D1. A function or method name says what it returns or does. Its last camel-case word is none of `At`, `To`, `From`, `For`, `Of`. | done |
| D2. One table, `libs/conventions/namewords/refused-words.yaml`, lists each refused word with the reason a report shows. Both rules read it; `.golangci.yml` no longer lists words. | done |
| D3. Go: `namewords` embeds the table and judges `FuncDecl` names, with their receivers, by the last camel-case word, so `Format`, `Platform` and `Atom` never match. Call sites are never judged. | done |
| D4. A method is exempt only when an interface declared outside the module requires its name (`io.ReaderAt.ReadAt`, a third-party interface), found through `go/types`. The `module` setting is `github.com/egladman/magus`, so an interface magus declares is judged like any method, and its offenders are renamed with their implementations. | done |
| D5. Buzz: `hack/lint/names-say-what-not-where.buzz` walks `buzz\parse` for each `fun`, `extern fun` and object method. A function literal has no name to judge. Generated Buzz under `gen/` is judged; `testdata/` is not. | done |
| D6. Serialized names are never judged: JSON and YAML keys, struct tags, op strings, flag and config keys. A Buzz name holding an underscore is one the host dispatches by string (a target, a spell op, a provider op such as `approval_at`), so it is serialized. | done |
| D7. Each project's `analyzers.yaml` holds today's offenders under `namewords.baseline`, `file: [Recv.Name or Name]`. A `.go` row is namewords', a `.buzz` row the Buzz rule's. An entry that no longer offends fails, so the list only shrinks. | done |
| D8. Baselines for `libs/pine`, `libs/ssg` and `libs/train` (9 Buzz offenders). | planned |
| D9. The renames, each generated name fixed where its generator derives it (`exportTo`, `terminalStyleAt`, `createFrom`, `replaceFrom`). | planned |

### Principles checked

- [Clear is better than clever](../design/principles/clear-is-better-than-clever.md): a name that states its result is read once; one that states a position is read with its body.
- [Enforcement, not pinky promises](../design/principles/enforcement-not-pinky-promises.md): the rule lives in two analyzers and a table, not in a style guide.
- [A file a person edits is YAML](../design/principles/a-file-a-person-edits-is-yaml.md): the word table and the baselines are YAML a person types; the binary carries no word list of its own.
- [One source, every door](../design/principles/one-source-every-door.md): the Go and Buzz rules read one table, so a word and its reason cannot drift between languages.
- [magus is its own first consumer](../design/principles/magus-is-its-own-first-consumer.md): the outside-the-module exemption reads the `module` setting, not this repository's path, so a consumer's interfaces are judged the same way.
- [A deliberate break never merges red](../design/principles/a-deliberate-break-never-merges-red.md): the `suffixes` setting is removed with no shim; a configuration that sets it fails to load and names the key.
- [Move fast, leave nothing worse](../design/principles/move-fast-leave-nothing-worse.md): the baseline admits today's names and refuses a new one.

## Alternatives

**A regular expression over source text.** It matches call sites, strings and
comments, and it cannot tell a method an outside interface requires. The scan
that tried it counted 88 Buzz offenders where the parser finds 209. Revisit
never: both languages have a parser this tree already ships.

**A list of exempt method names (`ReadAt`, `WriteTo`, `ReadFrom`).** A name list
exempts a method that only shares the name; `Sink.WriteTo(path string)` does not
satisfy `io.WriterTo` and stays judged. Revisit if `go/types` cannot load a
package the rule must judge.

**Exempt magus's own interfaces too.** Then `vcs.ReadFileAt`, implemented by six
types, would never move. The person ruled that an interface magus declares is
renamed with its implementations. Revisit if a magus interface mirrors a name
another system fixes, as a wire protocol would.

**Refuse `By`, `With`, `On` and `In`, or suffix groups such as `Async`, `Fn`,
`Helper`.** The person ruled them situational: `sortBy` and `joinWith` name what
they do. Revisit with a counted set of offenders where the word misled a reader.

**A permanent exit for `approval_at`.** The queue provider reads the Buzz
function name as its op, so the name is serialized (D6). Revisit if the provider
maps ops through a table instead of the name.

**Two tables, one per language.** The words and reasons are the same; two copies
drift. Revisit if a language needs a word the other must not refuse.

## Consequences

- A new name ending in a refused word fails `lint` at its file. A rename removes
  a baseline row, and a forgotten row fails as stale.
- The `suffixes` setting of `namewords` is gone; `.golangci.yml` sets `module`.
  The plugin test that passed `suffixes` must drop it.
- The Buzz rule walks the tree once more for generated Buzz, which the
  analyzers' walk prunes.
- 386 baseline rows wait on rename sweeps (D9). Generated names move at their
  generator, not file by file.

## Open questions

- Should `namewords` judge an interface's method declarations directly, not only
  their implementations? An interface with no implementation in the tree is
  judged nowhere today.
- Generated Go is skipped as before; should it be judged at its generator as the
  Buzz rule does?
