### Added

- **Scry reads machine and process memory on Linux and macOS.** The Go module
  `libs/scry` identifies a process by PID and start time and reports
  why a measurement was unavailable. Process records include the command line
  with likely credentials masked. Other sensitive text can still appear.
