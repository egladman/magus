### Added

- **Review a project's glossary with `proofread glossary --stdin`.** Supply
  Markdown and optional symbol names to see recurring phrases, acronym
  definitions and conflicting spellings alongside findings for a separate
  draft. Go callers can reuse `proofread.BuildGlossary` across drafts.
  Every finding keeps its original decision.
