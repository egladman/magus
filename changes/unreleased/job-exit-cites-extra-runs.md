### Fixed

- **A job's created files reach the push.** `job exit` grades a derived lint postcondition
  over the written files the job created since fork, so a refusal names them. A push counts a
  passing run over a path the pushed commit changed, even when the pushing checkout's tree
  lacks that file.
