### Changed

- **Breaking** Go callers replace `journal.CallKindJob` with `journal.CallKindServerActivity` for server completions and review notifications. Existing `"job"` records keep their meaning. The scheduler, inline review checks and catalog history replace `recorder.LastJob` with `recorder.LastServerCompletion` to look up a command in one workspace when several workspaces share a trail.
