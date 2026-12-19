### Changed

- **The architecture review skill places each concept, not each package.** A package
  that only half fits its destination is split or regrouped by concept, and each split
  is checked for cycles. The parent is questioned too, nesting follows the concepts,
  names come from the workspace's glossary, and options come as picks.
