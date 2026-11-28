### Added

- **A failed composed target's output names every failed `ctx.needs` member.** The
  descriptor records `failed_needs`, and `magus query output <ref>` and the unchanged-inputs
  hint name each. A member that ran as its own step carries the `ref` its run stored.
- **A member that ran inline is listed with no `ref`.** That is every member of a cached
  composer, and every cross-project member, named `<project>:<target>`. It records no output;
  its failure is in the composed target's own error.
