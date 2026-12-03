### Fixed

- **The VCS advisory names lines the guard accepts.** A test replays each advisory's
  commands through the guard as the role it was written for. The advisory lists paths
  with `magus vcs ls-files` instead of a refused substitution, and the stale-binary and
  unpinned-digest repairs name `./magus job pin <id>` for the root or an unleased caller.
- **Which magus commands read comes from the command tree.** The stale-binary rule
  reads each command's declared Effect; the hand list is gone, and `job wait` declares
  a local write.
- **An in-place `sed` is judged by its file operands.** Its script, `-e`/`-f` values and a
  BSD backup suffix, `''` included, no longer reach a denial as paths.
- **A substitution is judged by the programs in it.** `git log -1 $(git merge-base HEAD X)`
  reads, so it passes a stale binary; a substitution that writes is still refused.
- **An exec the job store refused binds nobody.** A binding to a row the store still
  records as declared no longer acts as a lease for the root or an unleased caller.
