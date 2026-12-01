### Added

- **magus confines each child on macOS.** `best-effort` and `required` start a child
  under `sandbox-exec` with a deny-by-default Seatbelt profile built from the same
  rules as landlock's: read, write and exec grants, lease narrowing, the cache dir and
  the private temp dir. `required` no longer refuses on macOS. Where `sandbox-exec`
  cannot apply a profile, as inside another sandbox, `best-effort` falls back to the
  binding checks (MGS2005) and `required` refuses with MGS2012, naming why.
- **`sandbox.Probe` and `sandbox.RequiredLevel` in safetyscissors.** `Probe` is the
  host question a policy without `WithKernelProbe` asks: the landlock ABI on Linux, 1
  where `sandbox-exec` applies a profile on macOS. The macOS probe now applies a
  profile once rather than checking the file exists. The base profile also grants
  writes through `/dev/fd`, so `echo >/dev/stdout` works confined.
