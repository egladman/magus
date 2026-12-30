### Added

- **Review a project's glossary with `proofread glossary --stdin`.** Supply
  Markdown and optional symbol names to see recurring phrases, acronym
  definitions and conflicting spellings alongside findings for a separate
  draft. Go callers can create a glossary with `proofread.NewGlossary`
  and reuse it across drafts.
  Every finding keeps its original decision.
