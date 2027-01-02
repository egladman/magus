---
title: Use the two-value type assertion
description: Ask whether an assertion held with `v, ok :=`; the one-value form panics.
tags: [go]
for: any
caught: [forcetypeassert]
origin: the maintainer's review notes
---

# Use the two-value type assertion

This panics as soon as `value` holds anything else:

```go
func Name(value any) string {
    return value.(string)
}
```

```text
forcetypeassert: type assertion must be checked
```

## Why

A value of type `any` comes from somewhere the compiler cannot check, such as parsed
JSON. Its shape is the sender's choice.

## Resolution

```go
func Name(value any) (string, error) {
    name, ok := value.(string)
    if !ok {
        return "", fmt.Errorf("name is a %T", value)
    }
    return name, nil
}
```
