---
title: "digression"
description: "A rule that is off by default: it reports a labeled detour or a general aside between related steps once a decisions table turns it on."
tags: [proofread, rules, digression, off]
aliases: [reference/prose/digression]
---

# digression

A rule that is off by default: it reports a labeled detour or a general aside between related steps once a decisions table turns it on.

## What it catches

A labeled detour or a general aside between related steps.

## Dimension

`structure`: the reader has to reconstruct the order or the purpose. A finding is counted on
the dimension of its rule, the cost it names to the reader.

## Why

A reader following a sequence has to pick it up again after an aside. The check looks for an explicit change of topic or a generic aside between steps that resume the same topic. A change of vocabulary alone says little. This rule stays off pending calibration.

## Default decision

The code is `PRF1044`. The decision depends on the kind of text judged:

| Kind                 | Default |
| -------------------- | ------- |
| `doc-comment`        | off     |
| `reference`          | off     |
| `principle`          | off     |
| `change-description` | off     |
| `agent-brief`        | off     |
| `guide`              | off     |
| `review-summary`     | off     |
| `review-inline`      | off     |
| `review-reply`       | off     |
| `diagnostic`         | off     |
| `agent-reply`        | off     |
| `code-comment`       | off     |

## Changing it

A decisions table sets this rule to `deny`, `advise` or `off`, for everything judged
or for the files a glob matches. Proofread reads the table from the file its
`-decisions` flag names:

```json
{
  "rules": {"digression": "deny"},
  "paths": {"blog/**": {"digression": "off"}}
}
```

`rules` applies to every file. A glob in `paths` applies to the files it matches, and the
last match wins. A rule set to `off` never reports.

## Seeing it

A finding names the rule, its code and the decision that applies, and links here:

```json
{"rule": "digression", "code": "PRF1044", "decision": "off", "url": "https://eli.gladman.cc/magus/reference/proofread/digression/"}
```

`proofread rules` prints this entry with every other rule's.

## See also

- [All proofread rules](index.md) - every rule, grouped by what it checks
- [Writing rules](../../conventions.md#writing-rules) - how the rules apply to this repository's pages and pull requests
- [The findings contract](https://github.com/egladman/magus/blob/main/libs/proofread/README.md#findings) - the fields every finding carries
