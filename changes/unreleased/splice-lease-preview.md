### Fixed

- Splice previews leave a one-write lease entry available. Applying the edit checks the current lease and spends the entry once, even when two writers apply concurrently.
