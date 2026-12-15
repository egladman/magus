# Benchmark analysis

[benchreport](../../cmd/benchreport/) turns existing trial artifacts into
a Markdown report. From the repository root, run `magus run agent-bench-report .`.
This reads saved runs without invoking an agent.

When investigating a surprising number, trace it through the three stages.
`extract` reads a run, `analyze` aggregates the measurements, and `report`
formats the comparison. [Metric definitions](metrics.md) explain which
trials count and how uncertainty is estimated.
