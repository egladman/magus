---
title: Nothing above the package clause
description: Write no comment above `package`, and no `doc.go`; put the words on the type they describe.
tags: [go]
for: taste
caught: [proofread/preamble]
origin: corrections from the maintainer
---

# Nothing above the package clause

The comment describes the package, and nothing below shows it:

```go
// Package example keeps a list of names in the order they were added.
package example

type Names []string
```

```text
proofread/preamble: 1 comment lines above the package clause. The owner's Go house style keeps nothing above the package clause but what Go tooling reads: //go:build, a //go: directive, a generated-code header. A package keeps no package comment, in doc.go or anywhere else.
```

## Why

A package comment is far from the code it describes, so it is the first to go stale.
A reader of `Names` never sees it.

## Resolution

Describe the type:

```go
package example

// Names keeps names in the order they were added.
type Names []string
```

Most Go projects do write one package comment. This is this repository's choice.
