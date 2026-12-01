---
title: python spell
generated_from: spells/python/spell.buzz
description: "Python toolchain spell: pytest, ruff check/format, and uv build/clean as magus ops."
tags: [python, spell, uv, pytest, ruff, tools]
---

# python

The `python` spell wires a Python project's tooling into a magusfile through `uv`. Tests, linting (ruff), and formatting run as `uv run` subcommands so they resolve from the project's locked environment.

**Runtime name:** `python` (source `spells/python/`)

**Version probe (python3):** `python3 --version`

## Passing arguments to ops

Every op is invoked as `python["<op>"](ctx, opts?)`. The first argument is the target's context, which is what carries the execution environment; the optional options map shapes the command itself:

| Key     | Type    | Description                                                                                                                                                                                                                                                                                                                                                                                                                                                                            | Source                                                                                         |
| ------- | ------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------- |
| `args`  | `[str]` | Extra arguments appended to the resolved command, replacing any trailing defaults the op declares (go-test's `./...`), so passing args also states the scope. Omit it and a bare `python["<op>"]()` keeps the defaults and forwards `magus run <target> -- <extra>` to the tool automatically; pass it to set the arguments explicitly, which replaces that passthrough. To keep the passthrough too, append the target's own `args` parameter: `{"args": ["-race", "./..."] + args}`. | [source](https://github.com/egladman/magus/blob/main/internal/interp/bindings/spell_object.go) |
| `stdin` | `str`   | Data written to the command's standard input.                                                                                                                                                                                                                                                                                                                                                                                                                                          | [source](https://github.com/egladman/magus/blob/main/internal/interp/bindings/spell_object.go) |


Working directory and environment are NOT options: they ride the context, as `python["<op>"](ctx.withCwd("sub"))` and `python["<op>"](ctx.withEnv({"CGO_ENABLED": "0"}))`. Only the context reaches the cache key, so an option-table cwd or env would change what the tool did while the key said otherwise; passing either as an option is an error.

Charms (the `:charm` suffix, e.g. `magus run test:rw`) are orthogonal: they patch the base argv, while these options add to it. See [Charms](../charms.md).

## pytest

A plain pytest runs marked tests too, so the default deselects each test kind and its charm drops that pair. pytest keeps only the last -m; the runner joins them. A command-line -m also replaces one in pytest's addopts, and an op resolved once with no project cannot read that config without guessing at it. A project's own expression is passed to this op, where the runner joins it with the kind filter.

**Command:** `uv run pytest -m '(not integration) and (not e2e)'`

### debug

Appends `-v`.

<details class="charm-patch">
<summary>JSON Patch</summary>

```json
[
  {
    "op": "add",
    "path": "/-",
    "value": "-v"
  }
]
```

</details>

### e2e

Drops `not e2e`, drops `-m`.

<details class="charm-patch">
<summary>JSON Patch</summary>

```json
[
  {
    "op": "remove",
    "path": "/5"
  },
  {
    "op": "remove",
    "path": "/4"
  }
]
```

</details>

### integration

Drops `not integration`, drops `-m`.

<details class="charm-patch">
<summary>JSON Patch</summary>

```json
[
  {
    "op": "remove",
    "path": "/3"
  },
  {
    "op": "remove",
    "path": "/2"
  }
]
```

</details>

### Example

<!-- magus-run-recorder -->
```buzz
// pytest runs the suite via `uv run`; here filtered to tests matching a keyword,
// so `magus run test` forks `uv run pytest -k integration`. The debug charm
// (`magus run test:debug`) adds -v.
import "magus";
import "magus/spell/python";

magus\project({ "spells": [python] });

export fun test(ctx: magus\Context, args: [str]) > void {
    python["pytest"](ctx, { "args": ["-k", "integration"] });
}
```

## ruff-check

**Command:** `uv run ruff check .`

### debug

Appends `-v`.

<details class="charm-patch">
<summary>JSON Patch</summary>

```json
[
  {
    "op": "add",
    "path": "/-",
    "value": "-v"
  }
]
```

</details>

### gha

Inserts `--output-format=github`.

<details class="charm-patch">
<summary>JSON Patch</summary>

```json
[
  {
    "op": "add",
    "path": "/3",
    "value": "--output-format=github"
  }
]
```

</details>

### rw

Inserts `--fix`.

<details class="charm-patch">
<summary>JSON Patch</summary>

```json
[
  {
    "op": "add",
    "path": "/3",
    "value": "--fix"
  }
]
```

</details>

### Example

<!-- magus-run-recorder -->
```buzz
// ruff-check lints via uv run ruff; the rw charm autofixes, gha annotates in CI.
import "magus";
import "magus/spell/python";

magus\project({ "spells": [python] });

export fun lint(ctx: magus\Context, args: [str]) > void {
    python["ruff-check"](ctx);
}
```

## ruff-format

**Command:** `uv run ruff format --check .`

### rw

Drops `--check`.

<details class="charm-patch">
<summary>JSON Patch</summary>

```json
[
  {
    "op": "remove",
    "path": "/3"
  }
]
```

</details>

### Example

<!-- magus-run-recorder -->
```buzz
// ruff-format checks formatting; the rw charm (magus run format:rw) rewrites in place.
import "magus";
import "magus/spell/python";

magus\project({ "spells": [python] });

export fun format(ctx: magus\Context, args: [str]) > void {
    python["ruff-format"](ctx);
}
```

## scip

External, so it runs only where magus.yaml lists python under spells.symbol_indexers. scip-python is a PATH binary (install it with mise, not as a project dep) and writes to MAGUS_SYMBOL_INDEX, never the tree.

**Command:** `scip-python index . --output $MAGUS_SYMBOL_INDEX`

## uv-build

build/clean are uv's own subcommands; pytest and ruff are tools uv merely runs, so they are named after the tool (pytest, ruff-check), not the `uv run` wrapper.

**Command:** `uv build`

### Example

<!-- magus-run-recorder -->
```buzz
// Wire uv-build into a build target: magus run build forks uv build.
import "magus";
import "magus/spell/python";

magus\project({ "spells": [python] });

export fun build(ctx: magus\Context, args: [str]) > void {
    python["uv-build"](ctx);
}
```

## uv-clean

**Command:** `uv clean`

### Example

<!-- magus-run-recorder -->
```buzz
// Wire uv-clean into a clean target: magus run clean forks uv clean.
import "magus";
import "magus/spell/python";

magus\project({ "spells": [python] });

export fun clean(ctx: magus\Context, args: [str]) > void {
    python["uv-clean"](ctx);
}
```

## uv-sync

**Command:** `uv sync --locked`

### update

Replaces `--locked` with `--upgrade`.

<details class="charm-patch">
<summary>JSON Patch</summary>

```json
[
  {
    "op": "replace",
    "path": "/1",
    "value": "--upgrade"
  }
]
```

</details>

