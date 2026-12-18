### Changed

- **A stalled run now says what it was waiting on.** MGS3012 lists each step waiting on an upstream and every goroutine's stack, grouped, and writes the full dump to `stall-goroutines-<pid>.txt` in the cache's `logs` directory. CI shard runs pass `--stall-timeout 10m`, so a stall fails in ten minutes, not at the job limit.
