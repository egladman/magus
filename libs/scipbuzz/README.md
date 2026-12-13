# scipbuzz

scipbuzz indexes Buzz files so editors and magus can find definitions and
references. `scip-buzz` writes `index.scip` in the working directory.
Go callers can use [Index](index.go) directly.

The indexer parses source without running it. If a reference points to the
wrong declaration, check [name binding](bind.go) and [module resolution](resolver.go).
If the right symbol points to the wrong bytes, check [positions.go](positions.go).
The indexer uses tokens to recover ranges missing from the syntax tree.

Add a small case under [the snapshot inputs](testdata/snapshots/input/),
run `magus run snapshots-generate:rw libs/scipbuzz`, and review the changed
ranges. Run `magus run test libs/scipbuzz` to check the snapshots and
verify that indexing is repeatable.
