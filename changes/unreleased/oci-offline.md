### Changed

- **The OCI client no longer reads `MAGUS_OFFLINE` itself.** Magus checks it
  before each registry and token request. Other users of `libs/oci` can set
  `Client.CheckRequest` to enforce their own network policy. A client with no
  check permits requests.
