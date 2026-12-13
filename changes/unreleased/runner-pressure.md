### Changed

- **Queue validation warns about memory pressure.** The GitHub Actions job logs host memory and swap usage when available memory falls below one eighth of the total or swap usage grows by 512 MiB. Run `magus queue validate -v` to see the same warnings locally.
