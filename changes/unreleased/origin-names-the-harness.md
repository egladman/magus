### Changed

- **Breaking: an origin's `host` is `harness` in Go, Buzz, `-o json` and new session and
  activity records.** Lease sources `agent`, `marker` and `env` read `binding`, `checkout`
  and `environment`, and their Go constants match. Older records are not converted: they
  show no harness, and a person answers their open requests. The job store's file still says
  `host`.
