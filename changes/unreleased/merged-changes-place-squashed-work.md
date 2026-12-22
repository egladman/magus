### Fixed

- **Squash-merged and integrated work no longer reads as waiting.** A job's head that a
  merged change's head holds is placed on main and names that change, even after the base
  edits the same files. `magus queue ls` on GitHub lists the 100 latest merges into the
  base among its merged changes for this. A finished job's head that a live job's checkout
  has merged is carried by that job and not counted on its own.
