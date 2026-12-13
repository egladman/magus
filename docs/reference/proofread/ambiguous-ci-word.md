---
title: "ambiguous-ci-word"
description: "A house-style rule, off until a decisions table turns it on: it reports CI in skill prose without a named target or host."
tags: [proofread, rules, ambiguous-ci-word, off]
aliases: [reference/prose/ambiguous-ci-word]
---

# ambiguous-ci-word

A house-style rule, off until a decisions table turns it on: it reports CI in skill prose without a named target or host.

## What it catches

CI in skill prose without a named target or host.

## Dimension

`conventions`: a house or genre convention is broken. A finding is counted on
the dimension of its rule, the cost it names to the reader.

## Why

The Magus ci target and host checks can require different actions. Name the intended one in the same sentence so the reader can follow the instruction without guessing.

## Default decision

The code is `PRF7005`. The decision depends on the kind of text judged:

| Kind            | Default |
| --------------- | ------- |
| `agent-brief`   | off     |
| `agent-compact` | off     |

House style ships `off`: the rule encodes one repository's conventions, not
a rule of plain writing. A repository turns it on in its decisions table.

## Changing it

A decisions table sets this rule to `deny`, `advise` or `off`, for everything judged
or for the files a glob matches. Proofread reads the table from the file its
`-decisions` flag names:

```json
{
  "rules": {"ambiguous-ci-word": "deny"},
  "paths": {"blog/**": {"ambiguous-ci-word": "off"}}
}
```

`rules` applies to every file. A glob in `paths` applies to the files it matches, and the
last match wins. A rule set to `off` never reports.

## Seeing it

A finding names the rule, its code and the decision that applies, and links here:

```json
{"rule": "ambiguous-ci-word", "code": "PRF7005", "decision": "deny", "url": "https://eli.gladman.cc/magus/reference/proofread/ambiguous-ci-word/"}
```

`proofread rules` prints this entry with every other rule's.

## See also

- [All proofread rules](index.md) - every rule, grouped by what it checks
- [Writing rules](../../conventions.md#writing-rules) - how the rules apply to this repository's pages and pull requests
- [The findings contract](https://github.com/egladman/magus/blob/main/libs/proofread/README.md#findings) - the fields every finding carries
