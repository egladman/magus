### Fixed

- **A run a signal stopped records how it ended.** Its journal closes with a `finished`
  line whose status is `cancelled` and whose `signal` names the signal, such as `SIGTERM`,
  where before the line was lost and a stop read like a crash. `job exec` files its
  attention row when it is cancelled or its command is killed by a signal, as it already
  did at the deadline. A magus process killed by SIGKILL still writes nothing, and its
  journal still reads as interrupted.
