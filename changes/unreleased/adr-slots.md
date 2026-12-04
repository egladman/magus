### Changed

- **ADR 0071 decides how every spell sizes and passes its slots; nothing is built
  yet.** A slot policy in the repository's Buzz claims a floor and a ceiling. Each spell
  op passes the grant as its tool's own flag, the grant stays out of cache keys, and
  every run ends with a slots report
  ([ADR 0071](docs/decisions/0071-a-spell-decides-its-slots-and-passes-them-as-flags.md)).
