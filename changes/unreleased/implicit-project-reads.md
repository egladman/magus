### Added

- **`magus doctor` advises when a target reads another project's files implicitly.**
  It checks declared input and update paths without expanding globs.
  For shared files, import the owning project and use
  `alias.file(...)`. For generated files, also use `ctx.needs` to name the target
  that produces the file. Doctor then skips the output overlap warning for that read.
