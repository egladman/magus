# testpairing

Two Go analyzers check where tests live. If you add a test for `resolver.go`,
put it in `resolver_test.go` in the same package.

- [testpair](pairing.go) matches test files to source files. For example,
  `resolver_linux_test.go` can pair with `resolver.go` because Go recognizes
  the platform suffix. `resolver_edge_cases_test.go` has no such exception.
- [testpairing](testpairing.go) checks package names. It also supports
  checks for `_unix` filenames and tests in `package main`.

Change the [fixtures](testdata/) alongside the rule. Run
`magus run test libs/testpairing` to check both analyzers.
The [Go runner](../analyzer/golang/registry.go) runs both checks.
Configure `testpairing` in the project's `analyzers.yaml`. The `testpair`
check accepts no settings.
