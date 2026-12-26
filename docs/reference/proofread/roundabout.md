---
title: "roundabout"
description: "An advisory by default: it explains, and blocks nothing, on a purpose infinitive of telling followed by a wh-clause (\"to say only what\", \"to describe when\"), and \"a separate X to V\"."
tags: [proofread, rules, roundabout, advise]
aliases: [reference/prose/roundabout]
---

# roundabout

An advisory by default: it explains, and blocks nothing, on a purpose infinitive of telling followed by a wh-clause ("to say only what", "to describe when"), and "a separate X to V".

## What it catches

A purpose infinitive of telling followed by a wh-clause ("to say only what", "to describe when"), and "a separate X to V".

## Dimension

`economy`: words that carry nothing. A finding is counted on
the dimension of its rule, the cost it names to the reader.

## Why

A reviewer called the shape clunky: "I want a fork's tier to say only what the work may spend, and a separate job kind to say what it may change" names two abstractions and wraps what each does in an infinitive. The direct form gives each subject its own verb: "the tier says what a job may spend; the kind says what it may change". It reads one sentence, so it judges a text of any length, where the voice rules wait for 200 words. Labeled against that reviewer's own merged pull request descriptions, it fired on none of 300; it advises until a labeling round measures it.

## Default decision

The code is `PRF4033`. The decision depends on the kind of text judged:

| Kind                 | Default |
| -------------------- | ------- |
| `change-description` | advise  |
| `review-summary`     | advise  |
| `review-inline`      | advise  |
| `review-reply`       | advise  |
| `issue`              | advise  |

## Changing it

A decisions table sets this rule to `deny`, `advise` or `off`, for everything judged
or for the files a glob matches. Proofread reads the table from the file its
`-decisions` flag names:

```json
{
  "rules": {"roundabout": "deny"},
  "paths": {"blog/**": {"roundabout": "off"}}
}
```

`rules` applies to every file. A glob in `paths` applies to the files it matches, and the
last match wins. A rule set to `off` never reports.

## Seeing it

A finding names the rule, its code and the decision that applies, and links here:

```json
{"rule": "roundabout", "code": "PRF4033", "decision": "advise", "url": "https://eli.gladman.cc/magus/reference/proofread/roundabout/"}
```

`proofread rules` prints this entry with every other rule's.

## See also

- [All proofread rules](index.md) - every rule, grouped by what it checks
- [Writing rules](../../conventions.md#writing-rules) - how the rules apply to this repository's pages and pull requests
- [The findings contract](https://github.com/egladman/magus/blob/main/libs/proofread/README.md#findings) - the fields every finding carries
