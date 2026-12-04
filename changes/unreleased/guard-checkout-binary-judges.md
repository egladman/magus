### Fixed

- **A checkout's own ./magus judges whenever it alone loads the tree.** The guard
  handed a call to a checkout's ./magus only when that build was newer than the
  binary running the hook, so a rebuild at an older commit stayed passed over even
  though nothing else could load the tree. A clean stamp that embeds the tree's
  contract, while the running binary embeds another, now judges whatever its build
  date. A held checkout still needs a commit every holder's authority holds.
- **The stale-binary deny refreshes the main checkout only in the main checkout.**
  A worktree is told to rebuild its own ./magus, and a live job's checkout names
  its placement and `magus job pin` in place of the main checkout's binary.
- **A job checkout whose contract moved is served the build into it.** When the
  checkout no longer carries its authority's contract, the guard serves
  `bootstrap-worktree.buzz --job <id> --into <checkout>`, which builds, places and
  pins, under the new `rule:stale-binary/into` situation. A workspace's placement
  script declares that situation to be served it.
