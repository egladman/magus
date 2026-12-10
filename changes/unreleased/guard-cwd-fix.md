### Fixed

- **A call that cds into another checkout is judged by that checkout.** A Bash line that
  runs `cd <checkout> && ...`, or a write that lands in another checkout, was judged by
  the session's own tree even after that checkout's ./magus took the call. The
  checkout's rules, cache and job row now apply in full.
