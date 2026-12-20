### Changed

- **`magus self update [VERSION|PATH]` replaces `magus self place`.** A version
  selects a signed release. An explicit path such as `./magus-new` runs local
  code after confirmation. A build stamp checks freshness only. On Unix,
  recovery uses the prior executable at `.magus-upgrade/magus`.
