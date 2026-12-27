### Changed

- **The guard judges a short pull request description's voice.** It pools the draft with the
  description it replaces and the author's recent replies, and runs `proofread --set` over
  them. Its findings are advice. With nothing to pool it says so.
