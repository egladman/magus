---
title: markdown spell
generated_from: libs/spell/markdown/spell.buzz
description: "Markdown docs spell: markdownlint and dprint for linting and formatting prose."
tags: [markdown, spell, docs, lint, tools]
---

# markdown

The `markdown` spell declares the Markdown language (`.md` and `.markdown`, with the HTML comment) and lints and formats it. `markdownlint` enforces style, and `dprint` checks formatting; the `rw` charm turns the check into an in-place rewrite. Markdown has no identifier or string literal, so the spell declares no encodings and a template for a `.md` file uses `raw` and `block`.

**Runtime name:** `markdown` (source `libs/spell/markdown/`)

**Version probe:** none

## Passing arguments to ops

Every op is invoked as `markdown["<op>"](ctx, opts?)`. The first argument is the target's context, which is what carries the execution environment; the optional options map shapes the command itself:

| Key     | Type    | Description                                                                                                                                                                                                                                                                                                                                                                                                                                                                              | Source                                                                                         |
| ------- | ------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------- |
| `args`  | `[str]` | Extra arguments appended to the resolved command, replacing any trailing defaults the op declares (go-test's `./...`), so passing args also states the scope. Omit it and a bare `markdown["<op>"]()` keeps the defaults and forwards `magus run <target> -- <extra>` to the tool automatically; pass it to set the arguments explicitly, which replaces that passthrough. To keep the passthrough too, append the target's own `args` parameter: `{"args": ["-race", "./..."] + args}`. | [source](https://github.com/egladman/magus/blob/main/internal/interp/bindings/spell_object.go) |
| `stdin` | `str`   | Data written to the command's standard input.                                                                                                                                                                                                                                                                                                                                                                                                                                            | [source](https://github.com/egladman/magus/blob/main/internal/interp/bindings/spell_object.go) |


Working directory and environment are NOT options: they ride the context, as `markdown["<op>"](ctx.withCwd("sub"))` and `markdown["<op>"](ctx.withEnv({"CGO_ENABLED": "0"}))`. Only the context reaches the cache key, so an option-table cwd or env would change what the tool did while the key said otherwise; passing either as an option is an error.

Charms (the `:charm` suffix, e.g. `magus run test:rw`) are orthogonal: they patch the base argv, while these options add to it. See [Charms](../charms.md).

## dprint

**Command:** `dprint check --config-discovery=ignore-descendants`

### rw

Replaces `check` with `fmt`.

<details class="charm-patch">
<summary>JSON Patch</summary>

```json
[
  {
    "op": "replace",
    "path": "/0",
    "value": "fmt"
  }
]
```

</details>

## markdownlint

**Command:** `markdownlint '**/*.md' '**/*.mdx'`

### Example

<!-- magus-run-recorder -->
```buzz
// markdownlint enforces Markdown style across the docs.
import "magus";
import "magus/spell/markdown";

magus\project({ "spells": [markdown] });

export fun lint(ctx: magus\Context, args: [str]) > void {
    markdown["markdownlint"](ctx);
}
```

## typos

**Command:** `typos --format brief --threads $MAGUS_SLOTS`

### fix

Appends `-w`.

<details class="charm-patch">
<summary>JSON Patch</summary>

```json
[
  {
    "op": "add",
    "path": "/-",
    "value": "-w"
  }
]
```

</details>

