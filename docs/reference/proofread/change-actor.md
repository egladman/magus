---
title: "change-actor"
description: "A house-style rule, off until a decisions table turns it on: it reports a first-person account of a change on a page: \"I fixed\", \"we added\", \"our patch\"."
tags: [proofread, rules, change-actor, off]
aliases: [reference/prose/change-actor]
---

# change-actor

A house-style rule, off until a decisions table turns it on: it reports a first-person account of a change on a page: "I fixed", "we added", "our patch".

## What it catches

A first-person account of a change on a page: "I fixed", "we added", "our patch".

## Dimension

`conventions`: a house or genre convention is broken. A finding is counted on
the dimension of its rule, the cost it names to the reader.

## Why

House style: a page names the code as the actor, since its reader takes every sentence as what the product does. A signed text (a pull request, a commit, an issue, a review, a changelog entry) speaks as its author, so the rule never runs on one: there "I fixed the retry" is the author talking. A page may still speak as the project ("we believe"). The rule is off unless a decisions table turns it on.

## Default decision

The code is `PRF5016`. The decision depends on the kind of text judged:

| Kind            | Default |
| --------------- | ------- |
| `reference`     | off     |
| `agent-brief`   | off     |
| `agent-compact` | off     |
| `guide`         | off     |
| `release-notes` | off     |
| `stylesheet`    | off     |

House style ships `off`: the rule encodes one repository's conventions, not
a rule of plain writing. A repository turns it on in its decisions table.

## Changing it

A decisions table sets this rule to `deny`, `advise` or `off`, for everything judged
or for the files a glob matches. Proofread reads the table from the file its
`-decisions` flag names:

```json
{
  "rules": {"change-actor": "deny"},
  "paths": {"blog/**": {"change-actor": "off"}}
}
```

`rules` applies to every file. A glob in `paths` applies to the files it matches, and the
last match wins. A rule set to `off` never reports.

## Seeing it

A finding names the rule, its code and the decision that applies, and links here:

```json
{"rule": "change-actor", "code": "PRF5016", "decision": "deny", "url": "https://eli.gladman.cc/magus/reference/proofread/change-actor/"}
```

`proofread rules` prints this entry with every other rule's.

## See also

- [All proofread rules](index.md) - every rule, grouped by what it checks
- [Writing rules](../../conventions.md#writing-rules) - how the rules apply to this repository's pages and pull requests
- [The findings contract](https://github.com/egladman/magus/blob/main/libs/proofread/README.md#findings) - the fields every finding carries
