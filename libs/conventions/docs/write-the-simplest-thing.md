---
title: Write the simplest thing that meets the need
description: Write the simplest thing that meets the need, with no mode, option or second path that nobody asked for.
tags: [go]
for: any
caught: []
origin: corrections from the maintainer, and the design pages
rank: 2
---

# Write the simplest thing that meets the need

Every caller wants JSON, and the function offers a choice:

```go
type Format int

const (
    JSON Format = iota
    Text
)

type Report struct {
    Name string `json:"name"`
}

func Render(r Report, f Format, indent string) ([]byte, error) {
    if f == Text {
        return []byte(r.Name), nil
    }
    return json.MarshalIndent(r, "", indent)
}
```

## Why

Each extra path is read, tested and kept working by people who never use it. The
need that shows up later is rarely the one that was guessed.

## Resolution

Do the one thing:

```go
type Report struct {
    Name string `json:"name"`
}

func RenderJSON(r Report) ([]byte, error) {
    return json.Marshal(r)
}
```

Add the second format when a caller needs it.
