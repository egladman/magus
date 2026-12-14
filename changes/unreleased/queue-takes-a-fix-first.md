### Added

- **The label `merge-queue: first` moves a queued pull request ahead of older ones.** Use it
  on the pull request that fixes a red main. It counts only from someone with write access,
  queues nothing by itself and relaxes no check. Several marked pull requests go oldest
  first, and a marked stack's top brings the whole stack.
- **A change listed out of turn says why.** `mergequeue.changes/v1alpha1` and the plan carry
  an optional `ahead` line on a change, and a provider's `QueueChange` has the same field.
