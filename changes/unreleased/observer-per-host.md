### Fixed

- **`magus doctor` judges `agent-observer` host by host.** A host whose harness wires
  no read hook is reported as advice, "read telemetry unavailable", where it failed
  the check before. A host that wires one and records no read still fails, even when
  another host records plenty. A harness spell declares the hook as `wiresReadHook`
  in `mgs_getLimits`.
