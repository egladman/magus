# Go and its Buzz translation

Compare Go functions with their [buzzgen](../../docs/buzzgen.md) translations.
The suite times loading and calling a loaded program separately.

## Add a workload

1. Write `Prepare` and `Run` in a new package under [natural](workloads/natural/).
2. Run `magus run buzzgen-bench-generate libs/gopherbuzz`. If the translator
   rejects the code, keep the original and adapt a copy under [bent](workloads/bent/).
3. Add the expected answer in [bench.go](bench.go) and test it in
   [bench_test.go](bench_test.go). Check repeated calls as well as the first.

[Results](results.md) include translation failures and allocation counts.
