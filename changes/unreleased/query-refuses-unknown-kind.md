### Changed

- **A query refuses a kind that does not exist (MGS7007).** `kind=func` or a typo could answer
  `absent`. `magus query`, `magus\graph().query`, the MCP query tool and the console now fail
  on a kind magus does not mint and no node carries. An empty `-o name` answer says why.
