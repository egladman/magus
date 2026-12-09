### Changed

- **Breaking for SDK callers: `magus.HumanOnly` is `magus.NeedsApproval`.**
  `types.Target.HumanOnly` and `HumanOnlyReason` are `NeedsApproval` and
  `NeedsApprovalReason`, with JSON keys `needs_approval` and `needs_approval_reason`.
  `types.TargetPolicy.HumanOnly` and `types.TargetPolicyIndex.HumanOnly` are
  `NeedsApproval`.
