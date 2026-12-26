### Fixed

- **`agent-authoring` judges `magus spell pull` by where it writes.** A pull into a
  literal directory the lease's write paths hold, or a literal temp directory outside the
  workspace, passes. Any other pull, including into the user cache, is refused with
  MGS3068 naming those places. Before, every pull was refused as unclassified (MGS3067).
