### Changed

- **Breaking: `emit` uses interpolation and encoding in its public API.** Start
  templates with `{{interpolation}}` and call `emit\interpolation(value, encoding:)`
  in Buzz. In Go, use `std.EmitInterpolation`, `types.Interpolation.Encoding`,
  and `types.EmitBadInterpolation` for MGS1066.
