### Fixed

- **Fixed a Buzz interpreter crash during parallel guard checks.** Guard rules and
  model-tier callbacks from one workspace load now take turns using its session.
  Rules from independent loads can still run concurrently.
