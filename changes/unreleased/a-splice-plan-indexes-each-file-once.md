### Changed

- **A splice plan finds each site's line once per file.** `splice\plan` kept one line
  index and one copy of the text per file, where it counted lines from the top of the
  file for every site and copied the file for every change. A plan of 128 changes to an
  8192-line file takes 29ms where it took 69ms and allocates 2.5 MB where it allocated
  56 MB; one change with 2048 sites takes 2.7ms where it took 20ms. Plans and refusals
  are unchanged.
