### Changed

- **`agent harness install` under a job lease now verifies.** It passes on a current
  tree, saying it wrote nothing, so a target that needs the install can run inside a
  job. Otherwise it fails and names each path. `--dry-run` now lists only the skill
  files that would change.
