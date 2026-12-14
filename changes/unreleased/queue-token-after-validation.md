### Fixed

- **Queue apply gets a fresh GitHub App token.** The queue waits for validation to finish before requesting the token. Slow checks no longer use up its one-hour lifetime. Early candidates now wait for the last validation job.
