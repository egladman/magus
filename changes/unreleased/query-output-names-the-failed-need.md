### Added

- **A failed composed target's output names each failed `ctx.needs` member that ran as its
  own step.** That is a same-project member of a `skip_cache` composer. The descriptor records
  `failed_needs`, each with its `target` and `ref`, and `magus query output <ref>` and the
  unchanged-inputs hint print the command that reads each one.
- **A member that runs inline is named only in the error text.** It records no output: every
  member of a cached composer, and every cross-project member.
