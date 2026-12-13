# Buzz standard library

This package implements the modules a Buzz program imports by name, such
as `math` and `fs`. Go programs call `buzzstd.Register(sess)` to make them
available in a gopherbuzz session.

When changing a function, compare its name, signature, and behavior with
the [pinned upstream revision](../version.go). Add a test beside the
implementation. Functions specific to magus belong in [the host library](../../../std/).
