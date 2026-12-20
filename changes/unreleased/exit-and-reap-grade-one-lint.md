### Fixed

- **`job exit` and `job reap` grade one lint run.** Exit, the wait and `job status` read the same lint postcondition over the same changed files, so a run exit took is no longer a different run at reap. The mismatch message renders both commands alike and names the files the run reads beyond the check's list.
