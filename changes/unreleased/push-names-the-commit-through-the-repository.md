### Fixed

- **A push from a removed checkout names its commit.** A line that pushes a full commit id
  from a directory that is gone is judged at that commit, read from the session's checkout of
  the same repository. A branch name there stays unread, and the refusal names the push to run
  from a standing checkout.
