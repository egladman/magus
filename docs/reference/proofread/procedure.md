---
title: "procedure"
description: "A rule that is off by default: it reports an instruction with a vague amount, an unnamed object or an unclear stopping point once a decisions table turns it on."
tags: [proofread, rules, procedure, off]
aliases: [reference/prose/procedure]
---

# procedure

A rule that is off by default: it reports an instruction with a vague amount, an unnamed object or an unclear stopping point once a decisions table turns it on.

## What it catches

An instruction with a vague amount, an unnamed object or an unclear stopping point.

## Dimension

`structure`: the reader has to reconstruct the order or the purpose. A finding is counted on
the dimension of its rule, the cost it names to the reader.

## Why

A reader may need a unit, a target or an observable result to follow a step. Short commands can be complete. This check looks for specific ambiguous wording in English instructions and stays off pending calibration.

## Default decision

The code is `PRF1045`. The decision depends on the kind of text judged:

| Kind          | Default |
| ------------- | ------- |
| `agent-brief` | off     |
| `guide`       | off     |

## Changing it

A decisions table sets this rule to `deny`, `advise` or `off`, for everything judged
or for the files a glob matches. Proofread reads the table from the file its
`-decisions` flag names:

```json
{
  "rules": {"procedure": "deny"},
  "paths": {"blog/**": {"procedure": "off"}}
}
```

`rules` applies to every file. A glob in `paths` applies to the files it matches, and the
last match wins. A rule set to `off` never reports.

## Seeing it

A finding names the rule, its code and the decision that applies, and links here:

```json
{"rule": "procedure", "code": "PRF1045", "decision": "off", "url": "https://eli.gladman.cc/magus/reference/proofread/procedure/"}
```

`proofread rules` prints this entry with every other rule's.

## See also

- [All proofread rules](index.md) - every rule, grouped by what it checks
- [Writing rules](../../conventions.md#writing-rules) - how the rules apply to this repository's pages and pull requests
- [The findings contract](https://github.com/egladman/magus/blob/main/libs/proofread/README.md#findings) - the fields every finding carries
