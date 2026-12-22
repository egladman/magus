### Fixed

- **Squash-merged and integrated work no longer reads as waiting.** A job head a merged
  change's head holds is placed on main, naming the change, though the base edited it
  since. On GitHub, `magus queue ls` lists the 100 latest merges for this. A head a live
  job's checkout merged is carried by that job.
