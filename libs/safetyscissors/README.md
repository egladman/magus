# safetyscissors

This Go library tracks work assigned to an agent. For example, a host can
assign a login fix, limit writes to `auth/**`, and require a passing test.
The host runs the test. The [job store](job/) records who held the job,
what they tried, and whether the evidence satisfies the check.

Start with [ExampleNew](safety_scissors_test.go). It opens a store, supplies
a check implementation, and creates a job. Each host defines how to validate
and compare its checks. The store saves them as JSON.

## Where to make a change

- Change job ownership and attempt validation in [job](job/).
- Change how child processes are confined in [sandbox](sandbox/).
- Change concurrency and memory limits in [budget](budget/).
- Change how file edits are planned in [tool/code](tool/code/). The host
  authorizes the edits and applies them.

[ADR 0050](../../docs/decisions/0050-the-harness-is-a-module-named-safetyscissors.md)
explains which decisions belong to the host.
