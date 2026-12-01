### Changed

- **Breaking: safetyscissors' sandbox drops `ABI`, `RequiredABI` and `LauncherFiles`.**
  `Probe` and `RequiredLevel` answer what `ABI` and `RequiredABI` did, on every
  platform. A caller closes every `ExtraFiles` entry a confining `Cmd` carries once it
  starts, and a file it appends lands after them; `KeepsArgv0` says whether the word
  before the command's arguments is its argv[0]. Refusals end with the remedy for the
  running platform, so macOS is never told to run Linux 6.2.
- **Breaking: `best-effort` below landlock ABI 3 runs a child unconfined.** It took the
  partial confinement of ABI 1 and 2 before; the kernel layer now counts as absent
  wherever it cannot deny truncation, and MGS2005 says so.
