### Fixed

- **The orchestrator role holds in every checkout of the repository.** A session that
  handed out a row in one checkout could still run lint or generate unrefused in
  another. The proof now sits beside the job store, in `orchestrators.jsonl`, which
  every checkout reads.
