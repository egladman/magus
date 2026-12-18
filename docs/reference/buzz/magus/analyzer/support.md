---
title: magus/analyzer/support module
generated_from: reference/buzz/
aliases: [modules/magus/analyzer/support]
description: support holds what analyzers share.
tags: [magus/analyzer/support, module, stdlib, magusfile]
---

# magus/analyzer/support

support holds what analyzers share.

> **Naming convention:** import the module under its bare name (`import "magus/analyzer/support"`), reach members with a backslash, and call methods in `camelCase`: `magus/analyzer/support\someMethod`.

## Methods

### read

read returns the file f names. The runner hands workspace-relative paths with no base;

**Signature:** `magus/analyzer/support\read(f) -> result\Result::<str>`

| Parameter | Type   | Optional | Description |
| --------- | ------ | -------- | ----------- |
| `f`       | `Path` |          |             |

**Returns:** result\Result::<str>

### named

named returns the handed-in file whose workspace path is p, or null.

**Signature:** `magus/analyzer/support\named(files, p) -> Path?`

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `files`   | `[Path]` |          |             |
| `p`       | `str`    |          |             |

**Returns:** Path?

### attributeGlobs

attributeGlobs are the patterns .gitattributes marks linguist-generated, as globs

**Signature:** `magus/analyzer/support\attributeGlobs(src) -> [str]`

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `src`     | `str` |          |             |

**Returns:** [str]

### rooted

rooted turns a gitignore-style pattern into a workspace glob. A leading slash, or a

**Signature:** `magus/analyzer/support\rooted(p) -> str`

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `p`       | `str` |          |             |

**Returns:** str

### lineAt

lineAt returns the 1-based line holding byte offset off of src.

**Signature:** `magus/analyzer/support\lineAt(src, off) -> int`

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `src`     | `str` |          |             |
| `off`     | `int` |          |             |

**Returns:** int

### findLine

findLine returns the line of the first occurrence of needle in src, or 0. A needle may

**Signature:** `magus/analyzer/support\findLine(src, needle) -> int`

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `src`     | `str` |          |             |
| `needle`  | `str` |          |             |

**Returns:** int

### targets

targets is magus\describe.graph(): every target of every project, read statically

**Signature:** `magus/analyzer/support\targets() -> result\Result::<TargetGraph>`

**Returns:** result\Result::<TargetGraph>

### projects

projects is magus\describe.project(): each project with its resolved source globs.

**Signature:** `magus/analyzer/support\projects() -> result\Result::<Projects>`

**Returns:** result\Result::<Projects>

### skipsCache

skipsCache is every target that declares skip_cache, keyed `<project>:<target>`,

**Signature:** `magus/analyzer/support\skipsCache() -> result\Result::<{str:bool}>`

**Returns:** result\Result::<{str:bool}>

### scalar

scalar is a YAML scalar as its text, the way a workflow's runner reads it. `cache: false`

**Signature:** `magus/analyzer/support\scalar(b) -> str`

| Parameter | Type              | Optional | Description |
| --------- | ----------------- | -------- | ----------- |
| `b`       | `serialize\Boxed` |          |             |

**Returns:** str

### has

has reports whether mapping b carries key, even with a null value.

**Signature:** `magus/analyzer/support\has(b, key) -> bool`

| Parameter | Type              | Optional | Description |
| --------- | ----------------- | -------- | ----------- |
| `b`       | `serialize\Boxed` |          |             |
| `key`     | `str`             |          |             |

**Returns:** bool

### pointer

pointer escapes a mapping key into one segment of a yaml\positions key.

**Signature:** `magus/analyzer/support\pointer(key) -> str`

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `key`     | `str` |          |             |

**Returns:** str

### magusfilePath

magusfilePath is the workspace path of the magusfile declaring project.

**Signature:** `magus/analyzer/support\magusfilePath(project) -> str`

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `project` | `str` |          |             |

**Returns:** str

### owners

owners is the projects among projects owning files, sorted: the deepest holding each

**Signature:** `magus/analyzer/support\owners(files, projects) -> [str]`

| Parameter  | Type    | Optional | Description |
| ---------- | ------- | -------- | ----------- |
| `files`    | `[str]` |          |             |
| `projects` | `[str]` |          |             |

**Returns:** [str]

### projectsOf

projectsOf is owners over the workspace's projects, the scope magus\graph(projects:) takes

**Signature:** `magus/analyzer/support\projectsOf(files) -> result\Result::<[str]>`

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `files`   | `[Path]` |          |             |

**Returns:** result\Result::<[str]>

### sorted

sorted returns keys in byte order, so a rule reports in the same order every run.

**Signature:** `magus/analyzer/support\sorted(keys) -> [str]`

| Parameter | Type    | Optional | Description |
| --------- | ------- | -------- | ----------- |
| `keys`    | `[str]` |          |             |

**Returns:** [str]

### staleness

staleness judges freshness per changed file. An out-of-date index that lists every

**Signature:** `magus/analyzer/support\staleness(idx, judging) -> Staleness`

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `idx`     | `any` |          |             |
| `judging` | `str` |          |             |

**Returns:** Staleness

### missing

missing is the finding a rule reports for a file it reads that the tree lacks.

**Signature:** `magus/analyzer/support\missing(p) -> Finding`

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `p`       | `str` |          |             |

**Returns:** Finding

### fixture

fixture writes files, each a workspace path and its content, under a new temporary

**Signature:** `magus/analyzer/support\fixture(files) -> result\Result::<[Path]>`

| Parameter | Type        | Optional | Description |
| --------- | ----------- | -------- | ----------- |
| `files`   | `{str:str}` |          |             |

**Returns:** result\Result::<[Path]>

### messages

messages is each finding's message, which is what most tests compare.

**Signature:** `magus/analyzer/support\messages(found) -> [str]`

| Parameter | Type        | Optional | Description |
| --------- | ----------- | -------- | ----------- |
| `found`   | `[Finding]` |          |             |

**Returns:** [str]

