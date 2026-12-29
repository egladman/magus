# Large monorepo benchmark

This fixture compares build tools on [large-monorepo](https://github.com/vsavkin/large-monorepo).
[setup.sh](setup.sh) prepares a checkout under `gen/`, applies local
configuration, and installs dependencies.

Run these commands from this directory.

```sh
./setup.sh
BENCH_DRY_RUN=1 ./bench.sh
MAGUS_BIN=~/.local/bin/magus ./bench.sh
```

Inspect the dry run before measuring. Edit [setup.sh](setup.sh) or
[the overlay](spells/) because rebuilding replaces `gen/`. See the
[dependency graph](dependency-graph.md) for the project layout.
