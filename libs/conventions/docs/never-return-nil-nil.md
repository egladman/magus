---
title: Never return nil, nil
description: Return a value or an error; when nothing was found, say so with an error or a `bool`.
tags: [go]
for: any
caught: [nilnil]
origin: corrections from the maintainer
---

# Never return nil, nil

The caller checks the error, finds none and uses a nil pointer:

```go
type User struct{ Name string }

func Find(users map[string]*User, id string) (*User, error) {
    user, ok := users[id]
    if !ok {
        return nil, nil
    }
    return user, nil
}
```

```text
nilnil: return both a `nil` error and an invalid value: use a sentinel error instead
```

## Why

Every caller has to know about the third answer. The one who forgets panics, far
from here.

## Resolution

Return an error the caller can test for:

```go
type User struct{ Name string }

var ErrNoUser = errors.New("no such user")

func Find(users map[string]*User, id string) (*User, error) {
    user, ok := users[id]
    if !ok {
        return nil, ErrNoUser
    }
    return user, nil
}
```

`nilnil` does not run on test files here.
