### Fixed

- **MCP splice checks live leases over stdio.** Agents launched with
  `magus mcp` can edit files their job owns. The server checks the shared
  job ledger on each request and refuses edits after the job ends.
