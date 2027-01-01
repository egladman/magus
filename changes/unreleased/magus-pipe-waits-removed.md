### Removed

- **Breaking for SDK callers: `Magus.PipeWaits` is gone.** Nothing calls it: `magus server status` reads the
  waits without opening a workspace.
