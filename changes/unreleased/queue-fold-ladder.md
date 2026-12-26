### Changed

- **A green queue gate covers every change beneath it.** `magus queue validate --only`
  gates the whole chain. A green records a merge for each change beneath, marked
  `covered_by`; apply merges each as its own commit once its rebuild matches. A red
  above the first change waits, sending nobody back. Here, partitions gate at 1, 2, 4
  .. n.
