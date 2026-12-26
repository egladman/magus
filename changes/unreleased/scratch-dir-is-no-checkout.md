### Fixed

- **A stray `magusfile.buzz` no longer makes a scratch directory another checkout.** A
  lease's write is refused as another checkout's only under a `magus.yaml`, or under a VCS
  checkout root that holds a magusfile, and the refusal names that file.
