### Fixed

- A job store migration no longer makes `jobs.jsonl` readable by other users. A build from
  `main` rewrote the 0600 file as 0644, so anyone who could reach its directory could read
  it. A migration now keeps the file's mode, which leaves an already widened file as it is
  until the next job write by a different build replaces it at 0600. `chmod 600` on
  `jobs/*/jobs.jsonl` under magus's state directory corrects one now.
