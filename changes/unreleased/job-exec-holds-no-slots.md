### Removed

- **Breaking: `magus job exec --slots`, and the broker's `Hold.Slots`, `Hold.Invocation`
  and `Hold.Ancestors`.** A `job exec --timeout` command holds no budget slots now; a magus
  it starts claims and waits for its own. Holds charged slots no step ran in, which
  deadlocked the broker. Drop `--slots`.
