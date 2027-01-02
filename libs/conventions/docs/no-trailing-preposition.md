---
title: No trailing preposition
description: Do not end a function name in At, To, From, For or Of; name what comes back.
tags: [go]
for: taste
caught: [namewords]
origin: corrections from the maintainer, and ADR 0089
---

# No trailing preposition

The name describes the argument, and not the result:

```go
func TokenFor(user string) string { return strings.ToUpper(user) }
```

```text
namewords: TokenFor ends in the word "For": it names who asks; name what comes back, as tokenFor becomes token or issueToken
```

## Why

`TokenFor(user)` leaves open whether the token is read, made or sent. The argument
already says whom it is for.

## Resolution

Name the action or the result:

```go
func IssueToken(user string) string { return strings.ToUpper(user) }
```

A method that an outside interface asks for, such as `WriteTo`, keeps its name.
