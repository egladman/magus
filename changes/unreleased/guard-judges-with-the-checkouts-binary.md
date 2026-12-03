### Fixed

- **A stale-binary refusal keeps its cause on every firing.** Its repeat no longer
  shortens to `denied again [stale-binary]`, so the hook's fallback trail names why no
  magus loaded the tree and the line that repairs it.
- **A holder ends its own job while its judge cannot load the tree.** `magus job exit
  <its own job>` passes the stale-binary rule, as the refusal already promised; another
  job's exit and a line that does more still wait.
