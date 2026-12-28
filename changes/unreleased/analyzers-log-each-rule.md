### Added

- **An analyzer run says what it is doing.** It logs the walk, the policies, each
  analyzer's time and file count, and a summary, on stderr. Under `magus run`, set
  `MAGUS_LOG_STREAM=1`. For each start, use `-v` with `magus buzz` or set
  `MAGUS_LOG_LEVEL=debug`. `MAGUS_LOG_SILENT=true` hides them all.
