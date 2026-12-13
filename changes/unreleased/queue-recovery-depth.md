### Changed

- **Bound queue speculation during recovery.** GitHub Actions validates at most three changes per partition, down from eight, reducing speculative work when the front fails. This can slow a healthy backlog; reconsider the cap once runners reliably return verdicts.
