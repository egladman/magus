### Fixed

- **`background-unbounded` speaks on a call the host moved to the background.** A
  foreground call that outlives the host's tool timeout was judged as foreground and then
  ran unbounded. On a root session's next call magus reads the move from the transcript and
  advises once per task, naming its id, its stop and the `magus job exec --timeout` form.
  Both wordings the host uses for the move are read.
- **`ambiguous-ci-word` arms only on what the person typed.** Host-wrapped blocks such as
  a `<system-reminder>` or another session's report are cut from a message before its topics
  are read, and a name holding `ci` (`ci-1a-cache`, `feat/ci-1a`, `ci.yml`) is not the word.
- **An unknown `job ls` points at `magus ls jobs`.** A word asking to list never gets a
  command that writes as the nearest suggestion.
- **A refused wait on a hosted CI run names the wait.** `busy-wait` and
  `background-unbounded` on `gh run` or `gh pr checks` name
  `magus job exec --timeout 30m -- gh run watch <run-id> --exit-status`, backgrounded.
