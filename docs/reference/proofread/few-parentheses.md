---
title: "few-parentheses"
description: "An advisory by default: it explains, and blocks nothing, on a draft with fewer parentheses per 100 words than 95 percent of its author's own windows of text."
tags: [proofread, rules, few-parentheses, advise]
aliases: [reference/prose/few-parentheses]
---

# few-parentheses

An advisory by default: it explains, and blocks nothing, on a draft with fewer parentheses per 100 words than 95 percent of its author's own windows of text.

## What it catches

A draft with fewer parentheses per 100 words than 95 percent of its author's own windows of text.

## Dimension

`stance`: the text reads as a verdict on a person, or as addressed to someone else. A finding is counted on
the dimension of its rule, the cost it names to the reader.

## Why

Runs only with a voice file. voice-drift ranks parentheses upward alone, since agent drafts used more of them than their author in voice-calibration, and summing the other direction into its score would weaken it. An author who sets asides in parentheses reads as someone else when a draft drops them all, so this rule judges that direction on its own: a draft of 200 words or more, or a set of short texts judged together, under the 5th percentile of the author's windows. An author whose 5th percentile is 0 is never judged, and that held for one author's 250 merged pull request descriptions, whose windows ran 0.3 parentheses per 100 words at the median. No firing has been labeled, so it advises.

## Default decision

The code is `PRF1042`. The decision depends on the kind of text judged:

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
  "rules": {"few-parentheses": "deny"},
  "paths": {"blog/**": {"few-parentheses": "off"}}
}
```

`rules` applies to every file. A glob in `paths` applies to the files it matches, and the
last match wins. A rule set to `off` never reports.

## Seeing it

A finding names the rule, its code and the decision that applies, and links here:

```json
{"rule": "few-parentheses", "code": "PRF1042", "decision": "advise", "url": "https://eli.gladman.cc/magus/reference/proofread/few-parentheses/"}
```

`proofread rules` prints this entry with every other rule's.

## See also

- [All proofread rules](index.md) - every rule, grouped by what it checks
- [Writing rules](../../conventions.md#writing-rules) - how the rules apply to this repository's pages and pull requests
- [The findings contract](https://github.com/egladman/magus/blob/main/libs/proofread/README.md#findings) - the fields every finding carries
