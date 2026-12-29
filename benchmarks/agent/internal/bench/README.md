# Benchmark analysis

From the repository root, run `magus run agent-bench-report .`.
[benchreport](../../cmd/benchreport/) creates a Markdown report from
saved trials without invoking an agent.

To trace a result, follow `extract` for individual runs, `analyze` for
aggregates, and `report` for formatting. [Metric definitions](metrics.md)
explain trial selection and uncertainty estimates.
