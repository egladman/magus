### Changed

- **Breaking: a stale or skewed magus is told to run the workspace's `checkout.bootstrap`
  script, in one line.** The guard's stale-binary, contract-skew and placement denials,
  MGS1021's contract skew and the job store's build refusal name
  `<judging magus> buzz <script> -- -C <checkout>`, the script `checkout.bootstrap`
  declares in magus.yaml. A worker is told to ask the main session to run it. A workspace
  that declares no script is told it fell back to `magus self update`. The
  relink-then-stamp pair, `ward.RelinkAndStampAt` and the root's exemption for a
  hand-typed `go build -o magus ./cmd/magus` or `go generate` are gone; the fresh-machine
  bootstrap keeps its exemption. No remedy names `job pin`.
