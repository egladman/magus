### Fixed

- **A subagent reads each refusal in full once.** A deny's full text is held per
  subagent as well as per session, so a subagent's first refusal no longer arrives as
  `denied again` because its parent met the same rule.
- **A repeated refusal keeps the command its verdict names.** Where a rule words its
  repair into the verdict and serves no remedy, `denied again [rule]` carries that line
  instead of the rule's summary.
