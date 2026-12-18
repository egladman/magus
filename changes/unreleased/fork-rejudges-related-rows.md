### Fixed

- **A fork keeps its built checkout when an unrelated job changes.** `job fork` refused at its
  re-check when any live job had changed since it was judged. It now refuses only for a
  job sharing its paths, checkout or lineage. For any other change it judges the jobs limits
  and shared-file holds again and records a current write proof.
