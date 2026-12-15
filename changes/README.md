# Changelog fragments

Add a file under [unreleased](unreleased/) when a change affects users.
A breaking change or a change to a public API covered by
[the release rules](../magusfiles/release/changelog.buzz) requires one.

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
