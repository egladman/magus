# Go and Buzz on the same inputs

Check that the [Go](workloads.go) and [Buzz](workloads.buzz) versions of each
workload agree before comparing timings.

Run the comparison from the repository root.

```sh
magus run go::go-test libs/gopherbuzz -- -run 'Agree|Twice' -bench . -benchmem -count=10 ./benchmarks/baseline/
```

When adding a workload, check the result twice to catch state left over
from the first call. Compare elapsed time and CPU time separately when a
runtime can do work on another thread. [Results and limitations](results.md)
explain how to interpret the difference.
