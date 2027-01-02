---
title: A command only parses and prints
description: Keep a command's file to reading its arguments and printing; put the work in a package.
tags: [go]
for: repository
caught: []
origin: a correction from the maintainer
---

# A command only parses and prints

The command decides which names are old:

```go
func Run(w io.Writer, names []string) error {
    old := make([]string, 0, len(names))
    for _, name := range names {
        if strings.HasPrefix(name, "old-") {
            old = append(old, name)
        }
    }
    _, err := fmt.Fprintln(w, strings.Join(old, "\n"))
    return err
}
```

## Why

Work inside a command can be reached only by running the command. The server, the
SDK and the tests each need it too.

## Resolution

Let a type that others can import decide:

```go
type Names []string

func (n Names) Old() Names {
    old := make(Names, 0, len(n))
    for _, name := range n {
        if strings.HasPrefix(name, "old-") {
            old = append(old, name)
        }
    }
    return old
}

func Run(w io.Writer, names Names) error {
    _, err := fmt.Fprintln(w, strings.Join(names.Old(), "\n"))
    return err
}
```
