### Fixed

- **A job whose checkout was deleted forks again.** A row holding a made checkout that is gone from disk
  is no longer wedged: the fork says so, drops the stale registration, and makes a new checkout at the
  old path or a new one, on the job's branch with its commits.
