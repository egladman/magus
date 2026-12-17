### Changed

- **Breaking: `libs/apiversion` is `libs/pure/revision`, in the new module `libs/pure`.**
  The import path `github.com/egladman/magus/libs/apiversion` becomes
  `github.com/egladman/magus/libs/pure/revision`, and the package `apiversion`
  becomes `revision`. The type keeps its name, so `apiversion.APIVersion` is
  `revision.APIVersion`. `ErrNewer` now reads `revision: newer than this reader`.
  The module requires and replaces `libs/pure` where it required `libs/apiversion`.
  magus is pre-1.0, so no alias or forwarding package stays behind.
