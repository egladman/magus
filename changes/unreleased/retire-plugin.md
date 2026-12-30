### Changed

Go lint runs the workspace checks through the native analyzer runner. Project
settings live in each project's `analyzers.yaml`. The installed golangci-lint
runs stock checks. The `libs/proofread` target `custom-gcl` and the two Go
plugin packages have been removed.
