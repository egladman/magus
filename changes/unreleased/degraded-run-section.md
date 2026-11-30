### Added

- **A run that loses a capability says so with a code, and the pull request advice lists
  it.** No bytecode store, session record, guard policy snapshot or broker is
  [MGS3061](https://eli.gladman.cc/magus/reference/codes/sandbox/MGS3061/) to
  [MGS3064](https://eli.gladman.cc/magus/reference/codes/sandbox/MGS3064/), a warning with
  a fix line. A run records each cause in `degraded.jsonl`; `degraded-runs` advice counts
  the stages that met it.
