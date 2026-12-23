### Fixed

- **Ending a job never loses its work.** Every end, removal and sweep first pins the
  job's head and uncommitted changes as `magus/jobs/<id>`: a local git ref, or a
  bookmark on Mercurial, Sapling and Jujutsu. Pins are never pushed. `magus doctor`
  fails on the `job-heads` check naming each job commit no ref holds.