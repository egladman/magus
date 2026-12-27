### Changed

- **Breaking: an origin's `host` is `harness`, in Go, Buzz, `-o json` and new session and
  activity records.** A lease source reads `binding`, `checkout` or `environment` where it
  read `agent`, `marker` or `env`. Older records are not converted: they show no harness,
  and a request recorded before this has to be answered by a person. The job store's own
  file still spells it `host`. The safetyscissors constants `LeaseSourceAgent`,
  `LeaseSourceMarker` and `LeaseSourceEnv` are `LeaseSourceBinding`,
  `LeaseSourceCheckout` and `LeaseSourceEnvironment`.
