# Comparing Buzz interpreters

Each [program](programs/) runs in separate gopherbuzz and upstream Buzz
processes. Timings include startup. Use the [VM benchmarks](../) to isolate
execution time.

Build gopherbuzz with `magus run buzz-build libs/gopherbuzz`.
Set `GOPHERBUZZ_BIN` and `GOPHERBUZZ_UPSTREAM_DIR` if the
[test runner](upstream_test.go) cannot find either executable. A missing
binary skips the comparison.

When adding a script, use syntax both interpreters accept and return a
small integer from `main` so the runner can compare exit codes.
[Recorded results](results.md) include the measurement conditions.
