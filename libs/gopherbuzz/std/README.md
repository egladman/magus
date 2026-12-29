# Buzz standard library

Call `buzzstd.Register(sess)` from Go to register standard modules such as
`math` and `fs` in a gopherbuzz session.

When changing a function, compare its name, signature, and behavior with
the [pinned upstream revision](../version.go). Add a test beside the
implementation. Functions specific to magus belong in [the host library](../../../std/).
