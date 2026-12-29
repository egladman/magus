# Changelog fragments

Document user-facing changes in [unreleased](unreleased/).
[Release rules](../magusfiles/release/changelog.buzz) require a fragment
for breaking changes and covered public API changes.

Name the file after the branch. Use one group per file and keep each
entry within 60 words. Start with a bold headline, indent continuation
lines by two spaces, and end with a period.

```markdown
### Removed

- **Breaking: the `exclusive` option, with no replacement.** A magusfile
  that sets it fails with MGS1038. Delete the key.
```

Groups are `Added`, `Changed`, `Deprecated`, `Removed`, `Fixed`, and `Security`.
A breaking entry starts with `Breaking:` or `Breaking for SDK callers:`.
Pair it with `!` after the type in the pull request title.

Run `magus run pr-changelog . -- "<title>"` to check the fragments against
the title. The release process folds them into the manifest.
