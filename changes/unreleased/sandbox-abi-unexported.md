### Changed

- **Breaking: safetyscissors' sandbox drops `ABI`, `RequiredABI` and `LauncherFiles`.**
  `Probe` and `RequiredLevel` replace `ABI` and `RequiredABI` on every platform. A
  caller closes a confining `Cmd`'s `ExtraFiles` once it starts; `KeepsArgv0` says
  whether the word before its arguments is argv[0]. Refusals name the running
  platform's remedy, so macOS is never told to run Linux 6.2.
- **Breaking: `best-effort` below landlock ABI 3 runs a child unconfined.** It took the
  partial confinement of ABI 1 and 2 before; the kernel layer now counts as absent
  wherever it cannot deny truncation, and MGS2005 says so.
