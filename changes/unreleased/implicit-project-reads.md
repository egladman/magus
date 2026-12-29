### Added

- **`magus doctor` advises when a target reads another project's files implicitly.**
  It checks the paths in input and in-place update declarations without expanding
  globs against files on disk. For shared files, import the owning project and use
  `alias.file(...)`. For generated files, also use `ctx.needs` to name the target
  that produces the file. Doctor then skips the output overlap warning for that read.
