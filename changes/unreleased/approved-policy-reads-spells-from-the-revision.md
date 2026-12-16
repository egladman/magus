### Fixed

- **The approved guard policy reads its workspace spells from the revision.** A committed
  magusfile that imports a workspace spell now finds and compiles that spell, and the
  modules beside it, through the approved reader, not the disk. A working tree that moves
  or deletes the spell no longer fails the approved load, which refused every change
  including the commit that would fix it. An uncommitted edit to the spell no longer
  changes the approved policy: the spell counts as a source the load read, so the guard
  evaluates the committed side beside it. A restore of `<import>/spell.buzz` is allowed while the
  policy does not load, as `<import>.buzz` already was.
