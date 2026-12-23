### Changed

- **`magus query` refuses a kind that does not exist (MGS7007).** `kind=func` or a typo could
  answer `absent`. A kind passes when magus mints it or a node carries it, so a script passing
  any other now fails. An empty `-o name` answer says why on stderr.
