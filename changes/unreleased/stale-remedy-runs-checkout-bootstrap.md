### Changed

- **Breaking: a stale or skewed magus is told to run the workspace's `checkout.bootstrap`
  script.** The stale-binary, contract-skew and placement denials, MGS1021 and the job
  store's build refusal name it; a worker asks the main session to run it. With no script
  declared, they fall back to `magus self update`. The root's hand-typed `go build`
  exemption is gone.
