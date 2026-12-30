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

### run

run takes workspace-relative files and the selected project's own settings.

**Signature:** `magus/analyzer/golang\run(project, files, passes, baselines, [environment]) -> [finding\Finding]`

| Parameter     | Type              | Optional | Description |
| ------------- | ----------------- | -------- | ----------- |
| `project`     | `str`             |          |             |
| `files`       | `[str]`           |          |             |
| `passes`      | `{str:{str:any}}` |          |             |
| `baselines`   | `{str:any}`       |          |             |
| `environment` | `{str:str}`       | yes      |             |

**Returns:** [finding\Finding]

