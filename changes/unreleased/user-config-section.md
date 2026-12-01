### Changed

- **Breaking: every user-only key moves under `user:`.** `jobs.model_tier_matrix`,
  `knowledge.workspaces`, `work.local_only` and `sources` become
  `user.model_tier_matrix`, `user.knowledge_workspaces`, `user.local_only` and
  `user.sources`. A repository's `magus.yaml` that sets any `user:` key is refused;
  the old keys are unknown.
