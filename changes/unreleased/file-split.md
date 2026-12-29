### Fixed

- **The file-split check recognizes separate Buzz programs.** Two files that each
  define `main` or each declare a Magus project can share a name prefix without
  a suggestion to combine them. The check still covers their helper files.
