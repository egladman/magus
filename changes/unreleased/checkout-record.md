### Added

- **Every checkout has one record, and two views print it.** `magus ls checkouts` lists
  each checkout with its phase, kind, policy, who is using it and what stops its
  removal; `magus describe checkout <dir>` details one. A script reads the same record
  with `checkout\list()` from `magus/checkout`, and Go with `std.CheckoutList`. Nothing
  new removes a checkout.
- **Breaking: the record says who uses a checkout, not which jobs do.** The key `jobs` is `used_by`, the kind `job` is `magus`, the
  protection key `job` is `used` and its reason names who is working in it. The table
  column is `USED BY`. A detached checkout reports an empty `branch`, and one with no
  commit an empty `head`.
