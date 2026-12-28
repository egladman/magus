### Fixed

- **Concurrent runs no longer lose stored records.** The call log and the recorded runtime
  events keep what one process writes while another rewrites the file.
- **An interrupted feedback mark no longer breaks later reads.** The unfinished line is
  skipped, and the next mark does not join it.
- **An unreadable job store is reported as an error**, not listed as having no jobs.
