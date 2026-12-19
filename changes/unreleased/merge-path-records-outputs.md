### Fixed

- **Merging job branches commits the outputs the merge left stale.** Branches each current on
  their own can stale a generated output together. `merge-job-branches --apply` now commits
  the declared outputs the bootstrap regenerates before building, folds them into the merged
  jobs' commits on `--into`, and shows a failed build's compiler errors.
