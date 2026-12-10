### Fixed

- **A call that cds into another checkout is judged by that checkout.** A session whose
  working directory is one checkout and whose Bash line runs `cd <checkout> && ...`, or
  whose write lands there, was judged by its own tree's rules, cache and leases even after
  the checkout's own ./magus took the call. The checkout's rules and job row now apply in
  full.
