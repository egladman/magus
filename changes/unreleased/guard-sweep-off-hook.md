### Changed

- **The job store lists live rows without sweeping.** `Store.List` takes `IncludingEnded()` and `Swept()`; by default it returns live rows and runs no landing probes, which brought the guard hook back under its deadline. Each landing probe now runs under a 2s timeout and stops with its context. `Unswept` is removed.
