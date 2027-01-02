### Added

- **A workspace can name the script that digests its magus build inputs.** Set
  `checkout.inputs` in `magus.yaml` to its workspace-relative path. `checkout\findBinary`
  looks up the known binary recorded for such a digest, and returns null when none is.
  The public Go package `vouch` keeps that index.
