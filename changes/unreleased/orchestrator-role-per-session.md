### Fixed

- **The orchestrator role holds in every checkout of the repository.** A session that
  hands out a row is refused groundwork for the rest of the session. The proof used to
  live in the checkout the row was handed out from, so the same session could run lint
  or generate unrefused in another checkout. The proof now sits beside the job store,
  in `orchestrators.jsonl`, which every checkout of the repository reads.
