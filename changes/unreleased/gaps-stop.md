### Fixed

- **A running row no binding names stops counting as a running try.** A taken row no
  live binding names has no holder. The job list reads its try as ended, the workspace
  Stop rule refuses an idle root once and names `job prune`, and `job prune` ends the
  row. The automatic sweep never ends one.
- **The workspace Stop rule answers inside its budget.** It reads unmerged branches only
  when the stop is a root's that no worker would wake, and the unmerged read spends at
  most half the time its caller has left.
- **`job fork` refuses a write path with a leading `**` before expanding it.** The
  declared string alone decides, so a dry run over a large tree answers at once with one
  MGS3043 per path. A deviation keeps the path and lets the full validation run.
