### Fixed

- **The approved guard policy reads its workspace spells from the revision.** Moving or
  deleting a spell the committed magusfile imports no longer fails the approved load and
  refuses every change, the fixing commit included. An uncommitted edit to that spell no
  longer changes the approved policy.
- **A restore of `<import>/spell.buzz` runs while the policy does not load**, as a
  restore of `<import>.buzz` already did.
