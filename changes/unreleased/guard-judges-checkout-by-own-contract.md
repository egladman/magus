### Fixed

- **The guard judges a job's checkout by the ./magus its row pins there.** A row whose
  branch changes the load contract was refused every call once a matching binary was
  placed, because that binary was set against the session tree at the row's authority.
  A pinned binary whose bytes still hash to the pin now passes when it carries its
  checkout's contract. One that carries neither its checkout's contract nor its
  authority's is refused with the workspace's placement line, run from the checkout the
  row was forked in, and its holder can still end the row.
