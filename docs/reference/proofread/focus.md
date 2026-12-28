---
title: "focus"
description: "A rule that is off by default: it reports a sentence repeated within one paragraph or list item once a decisions table turns it on."
tags: [proofread, rules, focus, off]
aliases: [reference/prose/focus]
---

# focus

A rule that is off by default: it reports a sentence repeated within one paragraph or list item once a decisions table turns it on.

## What it catches

A sentence repeated within one paragraph or list item.

## Dimension

`economy`: words that carry nothing. A finding is counted on
the dimension of its rule, the cost it names to the reader.

## Why

A second copy makes readers look for a distinction. The check compares neighboring sentences and recognizes a simple condition moved intact. It preserves case, values and word order within each clause. Repetition can be deliberate. This rule stays off pending calibration.

## Default decision

The code is `PRF1043`. The decision depends on the kind of text judged:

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
  "rules": {"focus": "deny"},
  "paths": {"blog/**": {"focus": "off"}}
}
```

`rules` applies to every file. A glob in `paths` applies to the files it matches, and the
last match wins. A rule set to `off` never reports.

## Seeing it

A finding names the rule, its code and the decision that applies, and links here:

```json
{"rule": "focus", "code": "PRF1043", "decision": "off", "url": "https://eli.gladman.cc/magus/reference/proofread/focus/"}
```

`proofread rules` prints this entry with every other rule's.

## See also

- [All proofread rules](index.md) - every rule, grouped by what it checks
- [Writing rules](../../conventions.md#writing-rules) - how the rules apply to this repository's pages and pull requests
- [The findings contract](https://github.com/egladman/magus/blob/main/libs/proofread/README.md#findings) - the fields every finding carries
