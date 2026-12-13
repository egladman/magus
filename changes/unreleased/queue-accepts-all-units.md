### Fixed

- **The merge queue validates a change that reaches every project.** `magus queue validate`
  refused `--all`, its own name for every project, as a unit that reads as an option, and
  stopped with exit 3. A unit a change names is still refused when it starts with `-`.
