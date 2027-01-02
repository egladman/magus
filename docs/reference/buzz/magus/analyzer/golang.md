---
title: magus/analyzer/golang module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/golang]
description: "golang runs a project's Go passes together so they share one typed package graph."
tags: [magus/analyzer/golang, module, stdlib, magusfile]
---

# magus/analyzer/golang

golang runs a project's Go passes together so they share one typed package graph.

> **Naming convention:** import the module under its bare name (`import "magus/analyzer/golang"`), reach members with a backslash, and call methods in `camelCase`: `magus/analyzer/golang\someMethod`.

## Methods

### catalog

catalog asks command what each of passes reports, by analyzer name.

**Signature:** `magus/analyzer/golang\catalog(project, passes, command) -> result\Result::<[Rule]>`

| Parameter | Type              | Optional | Description |
| --------- | ----------------- | -------- | ----------- |
| `project` | `str`             |          |             |
| `passes`  | `{str:{str:any}}` |          |             |
| `command` | `[str]`           |          |             |

**Returns:** result\Result::<[Rule]>

### run

run sends one project's settings and files to the command supplied by the workspace.

**Signature:** `magus/analyzer/golang\run(project, files, passes, baselines, command, [environment], [tree]) -> [finding\Finding]`

| Parameter     | Type              | Optional | Description |
| ------------- | ----------------- | -------- | ----------- |
| `project`     | `str`             |          |             |
| `files`       | `[str]`           |          |             |
| `passes`      | `{str:{str:any}}` |          |             |
| `baselines`   | `{str:any}`       |          |             |
| `command`     | `[str]`           |          |             |
| `environment` | `{str:str}`       | yes      |             |
| `tree`        | `str?`            | yes      |             |

**Returns:** [finding\Finding]

