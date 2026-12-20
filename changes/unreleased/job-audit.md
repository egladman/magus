### Breaking

- The activity API now calls background command completions and review notices
  `KIND_SERVER_ACTIVITY`. It replaces `KIND_JOB` at wire number 2.

### Added

- **The activity log records job changes and failed writes.** Each entry identifies
  the operation, the acting lease and the target job. A committed write stays
  marked as such even if a later step failed. Entries contain no job payload.
