---
title: magus/analyzer/runner module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/runner]
description: "runner runs a workspace's plan."
tags: [magus/analyzer/runner, module, stdlib, magusfile]
---

# magus/analyzer/runner

runner runs a workspace's plan.

> **Naming convention:** import the module under its bare name (`import "magus/analyzer/runner"`), reach members with a backslash, and call methods in `camelCase`: `magus/analyzer/runner\someMethod`.

## Methods

### walk

walk returns every file under root outside the pruned trees and the VCS ignore

**Signature:** `magus/analyzer/runner\walk(root, w) -> result\Result::<[str]>`

| Parameter | Type            | Optional | Description |
| --------- | --------------- | -------- | ----------- |
| `root`    | `str`           |          |             |
| `w`       | `analyzer\Walk` |          |             |

**Returns:** result\Result::<[str]>

### walkDirectories

walkDirectories is walk asking the VCS one directory at a time, as on a VCS other

**Signature:** `magus/analyzer/runner\walkDirectories(root, w) -> result\Result::<[str]>`

| Parameter | Type            | Optional | Description |
| --------- | --------------- | -------- | ----------- |
| `root`    | `str`           |          |             |
| `w`       | `analyzer\Walk` |          |             |

**Returns:** result\Result::<[str]>

### select

select matches files against globs in one pass. Only a matched file can hit a glob,

**Signature:** `magus/analyzer/runner\select(files, globs) -> result\Result::<Selected>`

| Parameter | Type    | Optional | Description |
| --------- | ------- | -------- | ----------- |
| `files`   | `[str]` |          |             |
| `globs`   | `[str]` |          |             |

**Returns:** result\Result::<Selected>

### inputs

inputs are the calls a's check gets over matched: one for the workspace, or one per

**Signature:** `magus/analyzer/runner\inputs(a, matched, tree) -> [analyzer\Input]`

| Parameter | Type                | Optional | Description |
| --------- | ------------------- | -------- | ----------- |
| `a`       | `analyzer\Analyzer` |          |             |
| `matched` | `[str]`             |          |             |
| `tree`    | `Tree`              |          |             |

**Returns:** [analyzer\Input]

### stamped

stamped is what the runner reports for f, which a reported: f with a's name and,

**Signature:** `magus/analyzer/runner\stamped(a, f) -> finding\Finding`

| Parameter | Type                | Optional | Description |
| --------- | ------------------- | -------- | ----------- |
| `a`       | `analyzer\Analyzer` |          |             |
| `f`       | `finding\Finding`   |          |             |

**Returns:** finding\Finding

### run

run applies each of analyzers to the files of tree its globs match and returns every

**Signature:** `magus/analyzer/runner\run(analyzers, tree, [driver], [paths]) -> result\Result::<Ran>`

| Parameter   | Type                  | Optional | Description |
| ----------- | --------------------- | -------- | ----------- |
| `analyzers` | `[analyzer\Analyzer]` |          |             |
| `tree`      | `Tree`                |          |             |
| `driver`    | `analyzer\GoDriver?`  | yes      |             |
| `paths`     | `[str]`               | yes      |             |

**Returns:** result\Result::<Ran>

### planned

planned is each finding about plan itself: an analyzer listed twice, one both used

**Signature:** `magus/analyzer/runner\planned(plan) -> [finding\Finding]`

| Parameter | Type            | Optional | Description |
| --------- | --------------- | -------- | ----------- |
| `plan`    | `analyzer\Plan` |          |             |

**Returns:** [finding\Finding]

### parse

parse reads --only, --firings, --session, --timings and the paths. It refuses any

**Signature:** `magus/analyzer/runner\parse(args, names) -> result\Result::<Selection>`

| Parameter | Type    | Optional | Description |
| --------- | ------- | -------- | ----------- |
| `args`    | `[str]` |          |             |
| `names`   | `[str]` |          |             |

**Returns:** result\Result::<Selection>

### pick

pick returns the analyzers sel runs: the one it names, or all, less those whose globs

**Signature:** `magus/analyzer/runner\pick(all, sel) -> result\Result::<[analyzer\Analyzer]>`

| Parameter | Type                  | Optional | Description |
| --------- | --------------------- | -------- | ----------- |
| `all`     | `[analyzer\Analyzer]` |          |             |
| `sel`     | `Selection`           |          |             |

**Returns:** result\Result::<[analyzer\Analyzer]>

### at

at keeps the findings located at one of paths, or every finding when paths is empty.

**Signature:** `magus/analyzer/runner\at(found, paths) -> [finding\Finding]`

| Parameter | Type                | Optional | Description |
| --------- | ------------------- | -------- | ----------- |
| `found`   | `[finding\Finding]` |          |             |
| `paths`   | `[str]`             |          |             |

**Returns:** [finding\Finding]

### slowestFirst

slowestFirst orders timings by wall time, slowest first.

**Signature:** `magus/analyzer/runner\slowestFirst(timings) -> [Timing]`

| Parameter | Type       | Optional | Description |
| --------- | ---------- | -------- | ----------- |
| `timings` | `[Timing]` |          |             |

**Returns:** [Timing]

### split

split is found as a Report: a finding of a judgment analyzer advises, and any other

**Signature:** `magus/analyzer/runner\split(found, analyzers, ran, timings) -> Report`

| Parameter   | Type                  | Optional | Description |
| ----------- | --------------------- | -------- | ----------- |
| `found`     | `[finding\Finding]`   |          |             |
| `analyzers` | `[analyzer\Analyzer]` |          |             |
| `ran`       | `int`                 |          |             |
| `timings`   | `[Timing]`            |          |             |

**Returns:** Report

### check

check runs plan over the tree under the working directory as sel says. A picked

**Signature:** `magus/analyzer/runner\check(plan, sel) -> result\Result::<Report>`

| Parameter | Type            | Optional | Description |
| --------- | --------------- | -------- | ----------- |
| `plan`    | `analyzer\Plan` |          |             |
| `sel`     | `Selection`     |          |             |

**Returns:** result\Result::<Report>

### fingerprint

fingerprint names a finding by its analyzer, path and message, so a moved line keeps

**Signature:** `magus/analyzer/runner\fingerprint(rule, path, text) -> str`

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `rule`    | `str` |          |             |
| `path`    | `str` |          |             |
| `text`    | `str` |          |             |

**Returns:** str

### stateFile

stateFile is firings.jsonl under $XDG_STATE_HOME/magus. Never commit it.

**Signature:** `magus/analyzer/runner\stateFile() -> result\Result::<str>`

**Returns:** result\Result::<str>

### firingLine

**Signature:** `magus/analyzer/runner\firingLine(f) -> result\Result::<str>`

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `f`       | `Firing` |          |             |

**Returns:** result\Result::<str>

### firingsOf

firingsOf is the lines a recorded run appends. Each finding is one line, deny when it

**Signature:** `magus/analyzer/runner\firingsOf(report, ran, at) -> [Firing]`

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `report`  | `Report` |          |             |
| `ran`     | `[str]`  |          |             |
| `at`      | `Firing` |          |             |

**Returns:** [Firing]

### declinedLines

declinedLines is one line for each analyzer plan declines, with its reason.

**Signature:** `magus/analyzer/runner\declinedLines(plan) -> [str]`

| Parameter | Type            | Optional | Description |
| --------- | --------------- | -------- | ----------- |
| `plan`    | `analyzer\Plan` |          |             |

**Returns:** [str]

### lint

lint runs plan as args say and prints what it found. Its value is the exit code: 1

**Signature:** `magus/analyzer/runner\lint(args, plan) -> result\Result::<int>`

| Parameter | Type            | Optional | Description |
| --------- | --------------- | -------- | ----------- |
| `args`    | `[str]`         |          |             |
| `plan`    | `analyzer\Plan` |          |             |

**Returns:** result\Result::<int>

