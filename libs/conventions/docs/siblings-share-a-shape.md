---
title: Siblings share a shape
description: Give functions that do the same kind of thing matching names, arguments and results.
tags: [go]
for: any
caught: []
origin: the maintainer's review notes
---

# Siblings share a shape

Three lookups, three verbs and two shapes:

```go
type Library struct {
    books, authors, shelves map[string]string
}

func (l Library) FindBook(id string) (string, bool) {
    book, ok := l.books[id]
    return book, ok
}

func (l Library) LoadAuthor(id string) string { return l.authors[id] }

func (l Library) FetchShelf(id string) (string, bool) {
    shelf, ok := l.shelves[id]
    return shelf, ok
}
```

## Why

Three verbs suggest three behaviors. The reader looks for a difference between find,
load and fetch, and there is none.

## Resolution

Pick one verb and one shape:

```go
type Library struct {
    books, authors, shelves map[string]string
}

func (l Library) Book(id string) (string, bool) {
    book, ok := l.books[id]
    return book, ok
}

func (l Library) Author(id string) (string, bool) {
    author, ok := l.authors[id]
    return author, ok
}

func (l Library) Shelf(id string) (string, bool) {
    shelf, ok := l.shelves[id]
    return shelf, ok
}
```
