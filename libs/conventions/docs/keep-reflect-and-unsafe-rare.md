---
title: Keep reflect and unsafe rare
description: Use `reflect` and `unsafe` only in the few packages that exist to hold them.
tags: [go]
for: repository
caught: []
origin: the Go proverbs
---

# Keep reflect and unsafe rare

Reflection reads a field that the type already has:

```go
type User struct{ Name string }

func Name(user any) string {
    field := reflect.ValueOf(user).FieldByName("Name")
    if !field.IsValid() {
        return ""
    }
    return field.String()
}
```

## Why

The compiler can no longer say that the field was renamed. The call keeps compiling
and starts to return nothing.

## Resolution

Name the type:

```go
type User struct{ Name string }

func Name(user User) string { return user.Name }
```
