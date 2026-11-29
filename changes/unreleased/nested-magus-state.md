### Fixed

- **A nested magus under a sandbox keeps its own state.** On Linux, a magus
  started by `magus\cmd` under a sandbox could not open its sealing key or write
  its session store or guard policy snapshot, and no broker could bind beside it.
  Only the nested process gets read and write there; its own Buzz and steps stay
  denied them.
