### Fixed

- **`train`'s Go checker finds the standard library with no `GOROOT` set.** A `-trimpath`
  binary knows its `GOROOT` only from the environment. Without it the checker read every
  standard package as empty, so a prediction with a type error could pass. It now asks
  `go env GOROOT`. When that fails it says so on stderr and scores no Go check.
