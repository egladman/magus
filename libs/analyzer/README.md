# analyzer

The record every analyzer is declared with, the finding it reports, the runner that
applies a workspace's plan, and the reader for each project's `analyzers.yaml`. The magus
binary serves each file as `magus/analyzer/<file>`, so any workspace imports it with
no checkout of magus. A magus checkout imports it from disk as `libs/analyzer/<file>`.

| file | holds |
| --- | --- |
| `analyzer.buzz` | `Analyzer`, its `Tier` and `Reach`, `Input`, `Plan`, `Walk`, `check` and `declined` |
| `finding.buzz` | `Finding` and `render` |
| `runner.buzz` | `lint`, the walk, selection by path or name, and the firings a run records |
| `policy.buzz` | `parse` and `read` for `analyzers.yaml`, and `owner` |
| `adapter.buzz` | `rule`, which declares a rule written to the `magus/lint` shape, and `configured`, which also hands it its settings |
| `support.buzz` | reading a handed-in file, line lookup, shared workspace reads and test fixtures |

## A workspace's plan

`analyzers.buzz` at the workspace root lists what runs and calls the runner:

```buzz
import "os";
import "libs/analyzer/analyzer" as analyzer;
import "libs/analyzer/runner" as runner;

fun main(args: [str]) > void !> any {
    final code = runner\lint(args, plan: analyzer\Plan{ own = [...], walk = analyzer\Walk{} });
    if (code.error -> e) {
        throw e.message;
    }
    if (code.value! != 0) {
        os\exit(code.value!);
    }
}
```

Import the library's modules under an alias. A plain file import merges their names
into the importer, and `Finding` would then shadow the one `magus` and `magus/lint`
declare.

`magus buzz analyzers.buzz -- <path>...` keeps the findings at those files, and
`-- --only <name>` runs one analyzer.

## What decides a finding

1. A plan that lists an analyzer twice, or both runs and declines it, is a finding.
2. A glob in an analyzer's `files` that matches no file is a finding, and the analyzer
   does not run.
3. The analyzer's `check` runs once per project, or once over the workspace when its
   reach is `workspace`. It gets that project's `settings` block.
4. A finding with no message, or with no fix from it or its analyzer, is refused.
5. A finding of a `judgment` analyzer prints as advice and never fails the run.

## `analyzers.yaml`

One top-level key per analyzer, each holding `settings`, `baseline` and `exits`, plus
`zones`. A person types it. A project with none gets the strict defaults. The runner hands
an analyzer its `settings`; each analyzer still reads its own `baseline` and `exits` rows.

## Catalog

Each rule below is one file. It exports its `NAME` and a constructor that returns the
`Analyzer`. A constructor's globs default to the rule's own reads; pass a list to widen them.

| file | constructor | flags | settings |
| --- | --- | --- | --- |
| `lockfiles-are-sorted.buzz` | `lockfiles(reads)` | a lockfile whose entries are out of order | `encoder-ordered`: lockfiles an encoder orders, each with its reason |
| `markdown-carries-no-mermaid.buzz` | `nomermaid(reads)` | a Mermaid fence in Markdown | |
| `magusfiles-hold-no-tests.buzz` | `magusfiles(globs)` | a `test` block in a magusfile | |
| `package-manifests-carry-no-scripts.buzz` | `manifests()` | a `scripts` block in a `package.json` | |
| `package-install-targets-never-replay.buzz` | `installs()` | an install target the cache can replay | |
| `generated-go-packages-name-their-owner.buzz` | `generatedpackages()` | a Go package directly in `gen/` or a shared generated package name | |
| `generated-code-lives-in-gen.buzz` | `generatedcode()` | generated code outside a `gen/` directory, or hand-written code in one | `exempt`: path to reason; a stale entry fails |
| `stubs-never-reach-main.buzz` | `stubs(spells)` | a stub that reaches the main branch | |

This repository's remaining rules live in `hack/lint` and run through the adapter.

## Adopting the catalog

A workspace adopts a rule by importing it from the binary. It copies nothing. One file is
the whole plan:

```buzz
// analyzers.buzz
import "os";
import "magus/analyzer/analyzer" as analyzer;
import "magus/analyzer/runner" as runner;
import "magus/analyzer/lockfiles-are-sorted" as lockfiles;
import "magus/analyzer/markdown-carries-no-mermaid" as nomermaid;
import "magus/analyzer/generated-code-lives-in-gen" as generatedcode;

fun main(args: [str]) > void !> any {
    final plan = analyzer\Plan{
        use = [lockfiles\lockfiles(), nomermaid\nomermaid(), generatedcode\generatedcode()],
        walk = analyzer\Walk{},
    };
    final code = runner\lint(args, plan: plan);
    if (code.error -> e) {
        throw e.message;
    }
    os\exit(code.value!);
}
```

Its settings go in the workspace's own `analyzers.yaml`:

```yaml
lockfiles-are-sorted:
  settings:
    encoder-ordered:
      proto/buf.lock: buf writes it in its own order
```

`cmd/magus/testdata/script/analyzer_catalog.txtar` runs this shape and seeds one
violation of each rule.

## The go spell's golangci-lint default

`spells/golang/golangci.yml` holds the stock linters, their settings and the reason
each is on. `composed` in `spells/golang/golangci.buzz` lays a workspace's
`.golangci.yml` over it and writes the result under `.magus`. A map merges key by key.
`linters.enable` adds linters, `linters.disable` removes them, and `exclusions.rules`
appends. A workspace without a `.golangci.yml` passes `""` and lints with the default.
