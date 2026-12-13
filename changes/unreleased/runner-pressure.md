### Changed

- **Queue validation reports memory pressure with debug logging.** Rerun the GitHub Actions job with debug logging to see host memory and swap warnings while the gate runs. Locally, set `MAGUS_LOG_LEVEL=debug` or run `magus queue validate -v`.
