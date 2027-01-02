---
title: Spell words out
description: Write whole words in function names; `ctx`, `err` and local variables may stay short.
tags: [go]
for: taste
caught: [namewords]
origin: corrections from the maintainer
---

# Spell words out

`Src` saves three letters:

```go
func ReadSrc(path string) ([]byte, error) { return os.ReadFile(path) }
```

```text
namewords: ReadSrc uses the short form "Src": spell the word out
```

## Why

A name is read and searched for far more often than it is typed. A search for
"source" does not find `Src`.

## Resolution

```go
func ReadSource(path string) ([]byte, error) { return os.ReadFile(path) }
```
