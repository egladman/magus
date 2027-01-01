### Added

- **`magus doctor` reports generated files outside a `gen` folder.** The
  `generated-placement` check (MGS1086) reads each target's `ctx.writesFiles` and the
  `Code generated ... DO NOT EDIT` marker. It is advice. `generated.allow` in magus.yaml
  names the paths a tool fixes, each with a reason.
