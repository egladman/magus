### Changed

- **`magus query` refuses a kind that does not exist (MGS7007).** `kind=func` or a typo used
  to match nothing and could answer `absent`. A kind is now accepted when magus mints it or a
  node of the graph carries it; anything else fails, so a script passing one now fails too.
  An empty `-o name` or `-o template` answer prints its verdict and nearest match on stderr.
