---
title: No interface until something needs one
description: Use the concrete type until a second implementation or a narrower view needs an interface.
tags: [go]
for: any
caught: []
origin: the maintainer's review notes, and the Go proverbs
rank: 5
---

# No interface until something needs one

One type implements the interface, and one function asks for it:

```go
type Store interface {
    Get(id string) (string, error)
}

type FileStore struct {
    Dir string
}

func (s *FileStore) Get(id string) (string, error) {
    data, err := os.ReadFile(filepath.Join(s.Dir, id))
    return string(data), err
}

func Title(s Store, id string) (string, error) {
    text, err := s.Get(id)
    return strings.ToUpper(text), err
}
```

## Why

The interface adds a name and a jump for the reader, and promises a choice that is
not there. A fake written for a test does not count as a second implementation.

## Resolution

Ask for the type there is:

```go
type FileStore struct {
    Dir string
}

func (s *FileStore) Get(id string) (string, error) {
    data, err := os.ReadFile(filepath.Join(s.Dir, id))
    return string(data), err
}

func Title(s *FileStore, id string) (string, error) {
    text, err := s.Get(id)
    return strings.ToUpper(text), err
}
```

Where people outside the project are meant to plug in their own, the interface comes
first.
