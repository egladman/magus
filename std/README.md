# magus host modules

This package exposes Go functions to Buzz programs running inside magus.
Use it for operations that depend on the host, such as running a process
or reading version control history. Portable language functions belong in
[the Buzz standard library](../libs/gopherbuzz/std/).

See [module.go](module.go) for declaration types. Match the Go
argument and return types. Run `magus run generate:rw .` and review
the regenerated bindings and reference pages.

[Examples](examples/) show how a magusfile calls these modules.
