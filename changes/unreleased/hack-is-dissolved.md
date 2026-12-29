### Changed

- **`hack/` is dissolved, and each file moves by what reaches it.** Guard policy
  goes to `guard/`, lint rules to `lint/`, scripts people and agents run to
  `.agents/skills/<skill>/script/`, and workflow Buzz to `.github/actions/`.
  `check-recorder-parity` and `cursor-audit` are deleted. Moves land in stages;
  unmoved files stay under `hack/` (ADR 0077).
