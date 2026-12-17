### Fixed

- **The changelog lint tests no longer write into the workspace.** Their fixtures go to a temp directory, and `lint` takes the fragment directory as a parameter, so a failed write fails its test instead of hiding behind a red check.
