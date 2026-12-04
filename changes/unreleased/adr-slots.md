### Changed

- **ADR 0071 decides how every spell sizes and delivers its slots; nothing is built
  yet.** A step claims a floor and a ceiling from a slot policy in the repository's Buzz,
  resolved from a magusfile `slots` pin down to a built-in default of at least two slots.
  Each spell op passes the grant as its tool's own flag, core's Go-only `GOMAXPROCS` and
  `-p` move into the go spell, the grant never enters a cache key, and every run ends with
  a `slots` report. It supersedes ADR 0031's floor of 1
  ([ADR 0071](docs/decisions/0071-a-spell-decides-its-slots-and-passes-them-as-flags.md)).
