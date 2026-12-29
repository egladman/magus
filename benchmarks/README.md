# magus benchmarks

[bench.sh](bench.sh) compares build tools on generated workspaces.
From this directory, preview the commands before running the comparison.

```sh
BENCH_DRY_RUN=1 ./bench.sh go 8
./bench.sh go 50
```

The second command runs the Go comparison and updates
[BENCHMARKS.md](BENCHMARKS.md). Check the fixture size, tool versions,
and cache state before comparing runs.

- [Fixtures](fixtures/) define the project layouts.
- [Large monorepo](large-monorepo/) uses a real TypeScript repository.
- [Agent trials](agent/) compare task outcomes and cost.
- [Dependency installation](install/) measures setup time.
