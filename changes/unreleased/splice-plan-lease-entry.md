### Fixed

- **A splice preview or refused apply leaves a one-write lease entry open.** An
  apply spends the entry just before it writes. When two writers race for one
  entry, one spends it. A loser under a lease is refused and can retry. A loser
  with no lease gets the leased-path advisory and writes, as an unattributed
  write always does.
