### Changed

- **Breaking change to skill installation.** `magus agent install` writes one
  directory per skill. Read `SKILL.md` first and follow its links into
  `reference.md`. Remove `--skill-form` from scripts and `form` from
  `HarnessSkills`. Harnesses now declare only the paths they read.
  `magus\workspace().skills()` returns one entry per name. Drop
  `SkillsOptions.form` and `Skill.form` from callers. The `SkillForm` enum
  is gone. Model tiers still select how much guidance a worker receives.
  `MAGUS_AGENT_EVAL_VARIANTS` now defaults to `installed`.
