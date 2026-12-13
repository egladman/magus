---
title: Development
page_type: overview
description: Build magus from source, find the project that owns a file, and run the checks affected by your change.
tags: [development, contributing]
---

# Development

This repository uses magus to build itself. The [project catalog](projects/)
lists the targets for each project and the dependencies between projects.

## Building from source

[Install a release](../guides/setup.md) to run the first build. From the repository root,
install the pinned tools and build the CLI.

```sh
mise install
magus run go-build .
```

Use `./magus` to run the binary you just built.

To bootstrap without a release, run the build target through Go. The compiler
requires the JSON experiment enabled in the repository's mise configuration.

```sh
GOEXPERIMENT=jsonv2 go run -trimpath ./cmd/magus run go-build --no-cache .
```

## Preparing a worktree

`magus vcs checkout` runs the repository's bootstrap. If you used
`git worktree add`, run it from a working magus checkout before editing
the new tree. Replace the path with the new worktree's absolute path.

```sh
./magus buzz hack/dev/bootstrap-checkout.buzz -- -C /path/to/worktree
```

The script builds magus, installs the agent hooks and skills, seeds the symbol
index, installs project dependencies, and builds proofread. For a docs change,
append `--install docs` to limit dependency installation. The script still
builds proofread.

## Finding the source of a change

The server diagram in the README is a generated SVG. Ask magus which project
owns the file and which target writes it.

```sh
./magus describe file docs/assets/gen/diagram-server-socket.svg
```

Edit the [diagram definition](https://github.com/egladman/magus/blob/main/docs/site/diagrams/server-socket.buzz)
and run `./magus run diagrams-generate:rw docs`. The generator reads the package
dependencies from the knowledge graph. Commit the updated SVG and JSON files
with the definition. CI checks that it can reproduce them.

## Running the tests

```sh
./magus run test docs   # check the documentation project
./magus affected ci     # check the projects your diff reaches
./magus run ci          # check the whole workspace
```

Read the [contributing guide](contributing/) before opening a pull request.
