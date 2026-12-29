---
title: magus.splice.v1alpha1
generated_from: reference/api/
description: Package magus.splice.v1alpha1 describes proposed text changes.
tags: [api, proto, connect, grpc, splice-v1alpha1]
---

# magus.splice.v1alpha1

Package magus.splice.v1alpha1 describes proposed text changes. Producers can emit ProtoJSON using the original proto field names.

Package `magus.splice.v1alpha1`, defined in `proto/magus/splice/v1alpha1/splice.proto`. Source: [splice.proto](https://github.com/egladman/magus/blob/main/proto/magus/splice/v1alpha1/splice.proto). Declares no service of its own; part of the [daemon API](../../index.md).

## Messages

### Fix

Fix proposes one indivisible change. A consumer must validate every edit against the original files before applying any of them. A proposal grants no permission to write.

Source: [splice.proto](https://github.com/egladman/magus/blob/main/proto/magus/splice/v1alpha1/splice.proto).

| Field         | Type                           | # | Description                                           |
| ------------- | ------------------------------ | - | ----------------------------------------------------- |
| `api_version` | string                         | 1 | The contract version must be "magus.splice/v1alpha1". |
| `edits`       | [repeated TextEdit](#textedit) | 2 | At least one edit is required.                        |

### Position

Position locates a UTF-8 byte boundary in the original file.

Source: [splice.proto](https://github.com/egladman/magus/blob/main/proto/magus/splice/v1alpha1/splice.proto).

| Field    | Type   | # | Description                                                  |
| -------- | ------ | - | ------------------------------------------------------------ |
| `line`   | uint32 | 1 | One-based line number. Only LF starts a new line.            |
| `column` | uint32 | 2 | One-based byte column within the line, counting UTF-8 bytes. |

### TextEdit

TextEdit replaces the original bytes in the half-open range [start, end). Both text fields must be present. At least one must be nonempty.

Source: [splice.proto](https://github.com/egladman/magus/blob/main/proto/magus/splice/v1alpha1/splice.proto).

| Field         | Type                  | # | Description                                                                                                                 |
| ------------- | --------------------- | - | --------------------------------------------------------------------------------------------------------------------------- |
| `path`        | string                | 1 | Workspace-relative path with slash separators.                                                                              |
| `digest`      | string                | 2 | "sha256:" followed by the lowercase hexadecimal SHA-256 digest of the entire original file, including any trailing newline. |
| `start`       | [Position](#position) | 3 | First position of the range, inclusive.                                                                                     |
| `end`         | [Position](#position) | 4 | Position immediately after the range, exclusive.                                                                            |
| `expected`    | string                | 5 | _optional_ Exact text in the range. For insertion, use "" and equal positions.                                              |
| `replacement` | string                | 6 | _optional_ New text for the range. For deletion, use "".                                                                    |

