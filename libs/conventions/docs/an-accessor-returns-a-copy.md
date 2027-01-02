---
title: An accessor returns a copy
description: Return a clone of a slice or map that the type owns, or an iterator over it.
tags: [go]
for: any
caught: [accessorclone]
origin: an analyzer in this repository
---

# An accessor returns a copy

The caller gets the team's own slice:

```go
type Team struct{ names []string }

func NewTeam(names []string) *Team { return &Team{names: slices.Clone(names)} }

func (t *Team) Names() []string { return t.names }
```

```text
accessorclone: Team.Names returns its own slice t.names: return slices.Clone or maps.Clone of it, or an iterator, so a caller never edits the owner's state
```

## Why

A caller who sorts the result also sorts the team. Nothing at the call shows it.

## Resolution

```go
type Team struct{ names []string }

func NewTeam(names []string) *Team { return &Team{names: slices.Clone(names)} }

func (t *Team) Names() []string { return slices.Clone(t.names) }
```
