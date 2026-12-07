### Changed

- **Breaking: the target key `human_only` is `needs_approval`.** Whoever supervises the
  agent may approve such a run, so the key no longer names who. Rename the key in each
  magusfile: this magus warns that it does not recognize `human_only` and no longer guards
  the target. The guard rule is `needs-approval`, so `magus\guard.builtins` takes
  `{"needs-approval": "advise"}`, and a harness spell's `mgs_renderPrompts` takes
  `needsApproval`.
- **Breaking for SDK callers: `magus.HumanOnly` is `magus.NeedsApproval`.**
  `types.Target.HumanOnly` and `HumanOnlyReason` are `NeedsApproval` and
  `NeedsApprovalReason`, with JSON keys `needs_approval` and `needs_approval_reason`.
  `types.TargetPolicy.HumanOnly` and `types.TargetPolicyIndex.HumanOnly` are
  `NeedsApproval`.
