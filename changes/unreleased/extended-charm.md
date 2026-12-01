### Removed

- **The `extended` charm and `integration-test` target.** Use `magus run test:integration` to run tagged Go tests, the native codec checks and the Bash and PowerShell completion checks. CI and the merge queue ask for `ci:gha,integration`. The separate `e2e` charm requires explicit selection.
