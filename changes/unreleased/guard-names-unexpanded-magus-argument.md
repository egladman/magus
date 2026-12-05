### Fixed

- **The guard names a shell variable in a `magus` argument.** `magus buzz $S/edit.buzz`
  was refused as [MGS3067](https://eli.gladman.cc/magus/reference/codes/sandbox/MGS3067/)
  with advice to use splice, which misled a worker already using it. It is now
  [MGS3069](https://eli.gladman.cc/magus/reference/codes/sandbox/MGS3069/): it names the
  variable and says to write the path in full. No variable is expanded.
