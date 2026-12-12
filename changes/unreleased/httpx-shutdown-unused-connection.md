### Fixed

- **The server stops promptly when a client holds a connection it never used.** An HTTP
  client may open such a connection as a spare. It kept shutdown waiting 5 seconds and
  made it report `context deadline exceeded`. A request already being answered still
  finishes.
