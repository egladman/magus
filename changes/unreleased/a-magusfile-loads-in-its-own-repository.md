### Fixed

- **A magusfile loads in its own repository.** Opening a workspace from another directory,
  as the guard does to judge `git -C <other> push` and as `magus -C <other> ls` does, read
  the top level's `vcs` and `fs` calls in the caller's directory. A magusfile that checks
  its own branch refused to load there, and the push was refused unjudged.
- **A push refused because its workspace did not open says why.** The refusal now carries
  the load error and the command that opens the workspace once it is fixed.
