# Go analyzers

The Buzz adapter groups passes by project and build environment. It sends a JSON
request to the command under `cmd` on standard input. Run the helper on the host
even when the target packages use a different architecture.

The request names the absolute workspace `root`, the workspace-relative
`project` and selected `files`. The `passes` map holds each enabled analyzer's
settings. The `baselines` map holds lists of project-relative `path` and diagnostic
`text` regular expressions. Both patterns must match when a row names both.
Rules with their own typed policy readers still read the project's
`analyzers.yaml`. The optional `environment` map configures the Go package loader.

The command returns an array of findings on standard output. Each finding names
its analyzer and workspace-relative file, a one-based line and column, and a
message. Invalid settings, package errors and failed passes stop the command
with a nonzero exit code.

A request with `catalog` set runs nothing. It returns the name of each enabled
analyzer and the first line of what it reports.

For a new Go check, add its typed constructor to `registry.go` and test the
registration. Use a fixture in `runner_test.go` when the check depends on how
the driver loads packages or reports findings.
