---
title: Magus reads the magusfile as written
order: 21
description: Magus reads the checked-in magusfile with its bundled Buzz runtime. Targets declare the generated files they maintain.
tags: [design, principle, codegen]
---

# Magus reads the magusfile as written

A developer with magus installed can open a workspace and read its build definition from the checked-in magusfile. Magus ships the Buzz runtime that reads that file. The workspace does not have to install a second language runtime, write bindings for the installed magus version, or compile a private copy of magus just to make its targets available.

A workspace can declare a target that writes source code. The target names the inputs it reads and the outputs it maintains. If another target needs that output before it can run, the workspace declares the dependency. A Go project can require Go for that work. A TypeScript project can require Node. Those requirements belong to the targets that use them.

Creating a file from a template carries a different promise. When emit creates a source file for a person to edit, that person owns the file after the write. When a target maintains a typed binding derived from a template, the template is the source of truth. Edit the template and rerun the target to refresh the binding. A missing binding must leave the workspace able to run the target that recreates it.

## Enforced by

- Magus reads the magusfile with its bundled Buzz runtime.
- Targets declare the inputs they read and the outputs they maintain. The drift
  gate fails when a checked-in output differs from a fresh run of its target.

## Good

A generated file this repository owns, declared by the target that writes it:

```buzz
export fun index_generate(ctx: magus\Context, args: [str]) > void !> any {
    ctx.writesFiles(["MAGUS.md"]);
    ctx.readsFiles(["magusfile.buzz", "../magus.yaml", "../internal/render/target_graph.go",
                    "../internal/render/md/md.go", "../internal/hint/cli_command.go"]);
    index\render("docs");
}
```

## Bad

```text
$ dagger init --sdk=go
$ git status
  new file: dagger.gen.go
  new file: internal/dagger/dagger.gen.go
```

The tool wrote code you must commit and regenerate on every tool upgrade, and a
version mismatch between that code and the engine is now your build failure.

## See also

- [Sit next to the tools, never in front of them](sit-next-to-the-tools.md)
- [Behavior is code, facts are data](behavior-is-code-facts-are-data.md)
- [Generated files](../../concepts/generated-files.md)
