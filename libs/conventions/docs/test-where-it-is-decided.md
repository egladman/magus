---
title: Test where the behavior is decided
description: Test a decision in the code that makes it, and replace only what reaches outside the program.
tags: [go]
for: any
caught: []
origin: corrections from the maintainer, and ADR 0083
---

# Test where the behavior is decided

The test starts a server to check how a number is chosen:

```go
// file: discount.go
func Discount(items int) int {
    if items >= 10 {
        return 15
    }
    return 0
}

func Handle(w http.ResponseWriter, r *http.Request) {
    items, err := strconv.Atoi(r.FormValue("items"))
    if err != nil {
        http.Error(w, "items is not a number", http.StatusBadRequest)
        return
    }
    fmt.Fprint(w, Discount(items))
}
// file: discount_test.go
func TestTenItemsGetADiscount(t *testing.T) {
    w := httptest.NewRecorder()
    Handle(w, httptest.NewRequest(http.MethodGet, "/?items=10", http.NoBody))
    assert.Equal(t, "15", w.Body.String())
}
```

## Why

When the test fails, the fault could be in the route, the parsing or the discount. It
also breaks whenever the page around the number changes.

## Resolution

Call the function that decides:

```go
// file: discount.go
func Discount(items int) int {
    if items >= 10 {
        return 15
    }
    return 0
}
// file: discount_test.go
func TestTenItemsGetADiscount(t *testing.T) {
    assert.Equal(t, 15, Discount(10))
}
```
