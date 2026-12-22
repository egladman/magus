### Added

- **Inspect memory with the standalone Scry command.** Run `scry ps` to list
  processes by footprint, then `scry show <pid>` for one process. Scry masks
  likely credentials, but other sensitive text can remain in arguments.
  `scry doctor` names the container engine socket it would read: the
  `unix://` path in `DOCKER_HOST`, or `/var/run/docker.sock` when it is unset.
