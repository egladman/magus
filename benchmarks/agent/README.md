# Agent benchmarks

Does an agent solve more tasks or spend fewer tokens when it has the
magus integration? Run the same model on the same [tasks](tasks/) with
different [worktree setups](arms/).

## Run a pilot

Review [the manifest](pilot.manifest) and its budgets first. A live run
requires an authenticated agent and incurs usage charges.

```sh
./benchmarks/large-monorepo/setup.sh
cd benchmarks/agent
./run.sh --manifest pilot.manifest
```

The [protocol](protocol.md) describes prerequisites, controls, and
publication. Use [the report tool](internal/bench/) to analyze existing
results without paying for another run.
