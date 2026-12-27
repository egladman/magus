### Changed

- **Breaking: `Origin.host` is `Origin.harness` in Buzz and Go.** The safetyscissors
  constants `LeaseSourceAgent`, `LeaseSourceMarker` and `LeaseSourceEnv` are
  `LeaseSourceBinding`, `LeaseSourceCheckout` and `LeaseSourceEnvironment`. Stored keys,
  stored values and `-o json` output are unchanged.
