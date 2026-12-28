---
title: magus/analyzer/policy module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/policy]
description: "policy reads a project's analyzers.yaml: one top-level key per analyzer, each holding settings, baseline and exits, plus zones."
tags: [magus/analyzer/policy, module, stdlib, magusfile]
---

# magus/analyzer/policy

policy reads a project's analyzers.yaml: one top-level key per analyzer, each holding settings, baseline and exits, plus zones.

> **Naming convention:** import the module under its bare name (`import "magus/analyzer/policy"`), reach members with a backslash, and call methods in `camelCase`: `magus/analyzer/policy\someMethod`.

## Methods

### file

file is the workspace path of project's analyzers.yaml.

**Signature:** `magus/analyzer/policy\file(project) -> str`

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `project` | `str` |          |             |

**Returns:** str

### owner

owner is the project holding path: the deepest project root path sits under, or "."

**Signature:** `magus/analyzer/policy\owner(path, projects) -> str`

| Parameter  | Type    | Optional | Description |
| ---------- | ------- | -------- | ----------- |
| `path`     | `str`   |          |             |
| `projects` | `[str]` |          |             |

**Returns:** str

### parse

parse reads text, the content of the file at path, into each analyzer's Policy. It

**Signature:** `magus/analyzer/policy\parse(text, path) -> result\Result::<{str:Policy}>`

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `text`    | `str` |          |             |
| `path`    | `str` |          |             |

**Returns:** result\Result::<{str:Policy}>

### read

read is the policy of project under root. A project with no analyzers.yaml has none,

**Signature:** `magus/analyzer/policy\read(project, [root]) -> result\Result::<{str:Policy}>`

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `project` | `str` |          |             |
| `root`    | `str` | yes      |             |

**Returns:** result\Result::<{str:Policy}>

### remaining

remaining is every baseline row in every project's analyzers.yaml under root, summed

**Signature:** `magus/analyzer/policy\remaining(projects, [root]) -> result\Result::<[Remaining]>`

| Parameter  | Type    | Optional | Description |
| ---------- | ------- | -------- | ----------- |
| `projects` | `[str]` |          |             |
| `root`     | `str`   | yes      |             |

**Returns:** result\Result::<[Remaining]>

### apply

apply is found with policy.exits applied, then policy.baseline. An exit drops the

**Signature:** `magus/analyzer/policy\apply(name, found, policy, file) -> [finding\Finding]`

| Parameter | Type                | Optional | Description |
| --------- | ------------------- | -------- | ----------- |
| `name`    | `str`               |          |             |
| `found`   | `[finding\Finding]` |          |             |
| `policy`  | `Policy`            |          |             |
| `file`    | `str`               |          |             |

**Returns:** [finding\Finding]

