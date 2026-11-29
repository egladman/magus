### Fixed

- **The `doctor` advisor installs the declared harnesses before it asks.** A fresh clone
  holds no hook wiring, so every pull request read `guard-wiring: harness wiring is
  incomplete` while the doctor job in the same run passed. A harness that fails to install
  or verify from the commit is still reported.
