### Changed

- **Queue validation logs runner pressure.** Every 30 seconds the job reports available memory and disk space, swap capacity and free space, cgroup memory stalls, and new out-of-memory events. Samples appear in the live log even if the runner later disconnects.
