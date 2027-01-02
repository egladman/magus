---
title: Name a getter for what it returns
description: Name a getter for the value it returns, without a `Get` prefix.
tags: [go]
for: any
caught: []
origin: corrections from the maintainer
---

# Name a getter for what it returns

`Get` adds a word and no meaning:

```go
type User struct{ name string }

func NewUser(name string) User { return User{name: name} }

func (u User) GetName() string { return u.name }
```

## Why

`user.Name()` reads as what it is. The standard library leaves `Get` out, so a
reader takes it to mean work, such as a request.

## Resolution

Drop the prefix:

```go
type User struct{ name string }

func NewUser(name string) User { return User{name: name} }

func (u User) Name() string { return u.name }
```

Generated code keeps its names, and so does a method an outside interface asks for.
