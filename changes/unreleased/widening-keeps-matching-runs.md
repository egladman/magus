### Fixed

- **A spec change sets aside only the runs it invalidates.** A filed run records the
  check it answered and the job's checkpoint. `job apply` and the wait keep a run whose
  postcondition, check and checkpoint still hold, so widening a job no longer reruns
  every check. `job apply` names each run it sets aside and why.
