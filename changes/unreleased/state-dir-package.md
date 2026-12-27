### Changed

- **Breaking for SDK callers: `vcs.StateDir`, `vcs.LegacyDir` and `vcs.Adopt` are gone.** Use `state.Dir(base, kind, root)` and `state.Base()` from the new `state` package instead.
