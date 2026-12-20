### Fixed

- **Workers can check the checkout bootstrap script.** The guard allows `magus buzz -t` and `--check` when they skip main. It still refuses a real bootstrap or flags it cannot parse.
- **A namespaced script's unexported main now runs.** `magus buzz` used to exit 0 having
  called nothing; it calls that main, as upstream Buzz does. `--check` now prints the reason
  of an unterminated interpolation, not only its position.
- **A Buzz call stack overflow is catchable on every path.** Direct recursion, and
  recursion through a callback, `CallValue`, a fiber or a collector, all stop at the
  1000-frame cap with one error, `vm.ErrStackOverflow`. A script `catch` binds its message;
  uncaught, the host gets it. No recursion reaches the Go stack.
- **A generated output with carve-outs is freed across checkouts.** A live row in another checkout no longer holds `internal/interp/bindings/gen/bridge/*.go`, so unrelated jobs stop taking turns regenerating it. Each branch regenerates its own copy and integration regenerates once. A row hand-editing a carved-out file is held as before.
- **Reap integrations whose branches already landed.** An empty integration can finish when magus verifies every declared branch is reachable from checkout HEAD and its checks passed.
- **`job exit` and `job reap` grade one lint run.** Exit, the wait and `job status` read the same lint postcondition over the same changed files, so a run exit took is no longer a different run at reap. The mismatch message renders both commands alike and names the files the run reads beyond the check's list.
- **A failed fork keeps its logs.** When a fork's bootstrap fails and magus removes the checkout it made, the run outputs that checkout stored are first copied into the forker's store, and the bootstrap's stderr is stored as one more output. The error names that ref, so `magus query output <ref>` still answers.
- **A job whose checkout was deleted forks again.** A row holding a made checkout that is gone from disk
  is no longer wedged: the fork says so, drops the stale registration, and makes a new checkout at the
  old path or a new one, on the job's branch with its commits.
- **Buzz, MCP and Go SDK job writes now check the checkout and caller.** A stale
  binary refuses the write with MGS1021. An HTTP caller cannot use a conflicting
  checkout binding, and a caller with no lease no longer inherits the daemon's.
- **`merge-job-branches.buzz --apply` merges in place into the checked-out branch.** When
  `--into` is the branch this checkout has checked out and its tracked files are clean, no
  scratch worktree is made and earlier commits on the branch stay untouched. A dirty tree
  refuses naming its paths. A branch that exists but is not checked out names both routes.
- **A job that deletes a package no longer owes a test or lint over it.** `job fork` reads
  the row's own `paths` postconditions that expect absent. It derives no lint over a file
  they cover and no test over a package whose every file they cover, and notes the
  postcondition that said so.
- **Jobs can claim a declared output glob before the directory exists.** A write path such as `console/gen/assets/*` must match the target’s output declaration exactly. The guard still refuses a wider glob or a bare directory.
- **MCP splice checks live leases over stdio.** Agents launched with
  `magus mcp` can edit files their job owns. The server checks the shared
  job ledger on each request and refuses edits after the job ends.
- **A shell line that does not parse now names why.** A stray backtick inside double
  quotes is refused as a backtick substitution, with single quotes or `$(...)` as the fix.
  Any other line that fails to parse is refused with the parser's position and message, where it
  once read "cannot classify".
- **A spec change sets aside only the runs it invalidates.** A filed run records the
  check it answered and the job's checkpoint. `job apply` and the wait keep a run whose
  postcondition, check and checkpoint still hold, so widening a job no longer reruns
  every check. `job apply` names each run it sets aside and why.
- **A struct with no exported fields now decodes.** The boundary decoder generator emitted an unused variable for such a struct, which did not compile. It now reads the value through the type's own `UnmarshalJSON` and refuses a type with none.
