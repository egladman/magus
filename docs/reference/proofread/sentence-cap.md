---
title: "sentence-cap"
description: "An advisory by default: it explains, and blocks nothing, on a sentence of a change description over 45 words."
tags: [proofread, rules, sentence-cap, advise]
aliases: [reference/prose/sentence-cap]
---

# sentence-cap

An advisory by default: it explains, and blocks nothing, on a sentence of a change description over 45 words.

## What it catches

A sentence of a change description over 45 words.

## Dimension

`economy`: words that carry nothing. A finding is counted on
the dimension of its rule, the cost it names to the reader.

## Why

A reviewer reads a description between other work, and a long sentence makes them hold its start until its end. Measured over 300 merged pull request descriptions, 228 sentences ran past 25 words and the longest ran 52; a cap of 45 fires on 2 of those descriptions. It reads one sentence, so it judges a text of any length, where the voice rules wait for 200 words. A code span counts as one word and a heading is not a sentence. It advises until a labeling round measures it.

## Default decision

The code is `PRF1017`. The decision depends on the kind of text judged:

| Kind                 | Default |
| -------------------- | ------- |
| `change-description` | advise  |

## Changing it

A decisions table sets this rule to `deny`, `advise` or `off`, for everything judged
or for the files a glob matches. Proofread reads the table from the file its
`-decisions` flag names:

```json
{
  "rules": {"sentence-cap": "deny"},
  "paths": {"blog/**": {"sentence-cap": "off"}}
}
```

`rules` applies to every file. A glob in `paths` applies to the files it matches, and the
last match wins. A rule set to `off` never reports.

## Seeing it

A finding names the rule, its code and the decision that applies, and links here:

```json
{"rule": "sentence-cap", "code": "PRF1017", "decision": "advise", "url": "https://eli.gladman.cc/magus/reference/proofread/sentence-cap/"}
```

`proofread rules` prints this entry with every other rule's.

## See also

- [All proofread rules](index.md) - every rule, grouped by what it checks
- [Writing rules](../../conventions.md#writing-rules) - how the rules apply to this repository's pages and pull requests
- [The findings contract](https://github.com/egladman/magus/blob/main/libs/proofread/README.md#findings) - the fields every finding carries
