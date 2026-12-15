# magus host modules

This package exposes Go functions to Buzz programs running inside magus.
Use it for operations that depend on the host, such as running a process
or reading version control history. Portable language functions belong in
[the Buzz standard library](../libs/gopherbuzz/std/).

Start with [module.go](module.go) for the declaration types.
When adding a method, keep the declared arguments and return types in
sync with the Go implementation. Regenerate the bindings and reference
pages with `magus run generate:rw .` and review the generated changes.

[Examples](examples/) show how a magusfile calls these modules.
