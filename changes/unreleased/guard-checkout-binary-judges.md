### Fixed

- **A checkout's own ./magus judges whenever it alone loads the tree.** A clean
  stamp that embeds the tree's contract, while the hook's binary embeds another,
  now judges whatever its build date. Before, an older rebuild was passed over
  though nothing else could load the tree. A held checkout still needs a commit
  every holder's authority holds.
- **The stale-binary deny refreshes the main checkout only in the main checkout.**
  A worktree is told to rebuild its own ./magus, and a live job's checkout names
  its placement and `magus job pin` in place of the main checkout's binary.
- **A job checkout whose contract moved is served the build into it.** When the
  checkout no longer carries its authority's contract, the guard serves
  `bootstrap-worktree.buzz --job <id> --into <checkout>`, which builds, places and
  pins, under the new `rule:stale-binary/into` situation. A workspace's placement
  script declares that situation to be served it.
