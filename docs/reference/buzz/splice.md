---
title: splice module
generated_from: reference/buzz/
aliases: [modules/splice]
description: "File changes as values: describe creations, replacements, removals, moves and symbol renames, fill code templates, then plan them under the lease, preview the diff and apply the..."
tags: [splice, module, stdlib, magusfile]
---

# splice

File changes as values: describe creations, replacements, removals, moves and symbol renames, fill code templates, then plan them under the lease, preview the diff and apply the plan.

> **Naming convention:** import the module under its bare name (`import "splice"`), reach members with a backslash, and call methods in `camelCase`: `splice\someMethod`.

<!-- -->

> [!NOTE]
> The examples below are reference-only. `splice` performs real IO (filesystem, process, network, or environment access) that the in-browser playground's sandbox cannot provide, so it is not registered there and its examples have no Run button. Pure-compute modules such as `strings` and `json` run their examples live in the page.

## Methods

### create

A change creating path holding content, the whole body. path must not exist when planned, unless it already holds exactly content. opts is a CreateOptions: mode is regular or executable.

**Signature:** `splice\create(path, content, [opts]) -> Change` - [source](https://github.com/egladman/magus/blob/main/std/splice.go)

| Parameter | Type             | Optional | Description |
| --------- | ---------------- | -------- | ----------- |
| `path`    | `string`         |          |             |
| `content` | `string`         |          |             |
| `opts`    | `map[string]any` | yes      |             |

**Returns:** map[string]any

**Example:**

```buzz
import "splice";
import "std";

fun main(args: [str]) > void !> any {
    final change = splice\create("std/examples/splice/testdata/new/notes.md", content: "# Notes\n");
    final preview = splice\diff(splice\plan([change]));
    if (preview.error -> err) { throw err.message; }
    std\print(preview.value!);
}
```

### createFrom

A change creating path holding template rendered for it. plan renders the template and refuses a render problem, a path named twice and an output with no final newline. opts is a CreateOptions.

**Signature:** `splice\createFrom(path, template, [opts]) -> Change` - [source](https://github.com/egladman/magus/blob/main/std/splice.go)

| Parameter  | Type             | Optional | Description |
| ---------- | ---------------- | -------- | ----------- |
| `path`     | `string`         |          |             |
| `template` | `map[string]any` |          |             |
| `opts`     | `map[string]any` | yes      |             |

**Returns:** map[string]any

**Example:**

```buzz
import "result";
import "splice";
import "std";

object Case { name: str, fn: str, arg: str, want: str }

// suiteFile loads one template per case, nests them in the suite template and
// plans the file the suite becomes.
fun suiteFile(dir: str, cases: [Case]) > result\Result::<splice\Change> {
    final parts = mut [<splice\Template>];
    foreach (c in cases) {
        final values: {str: any} = {
            "suite": "priceSuite", "test": "Test{c.name}", "pkg": "price",
            "fn": c.fn, "arg": c.arg, "want": c.want,
        };
        final one = splice\template("{dir}/case.go.tmpl", values: values);
        if (one.error -> err) { return result\Result::<splice\Change>{ error = err }; }
        parts.append(one.value!);
    }
    final values: {str: any} = {
        "testPkg": "price_test", "importPath": "example.com/shop/price",
        "suite": "priceSuite", "entry": "TestPriceSuite",
        "cases": splice\templateJoin(parts, sep: "\n"),
    };
    final whole = splice\template("{dir}/suite_test.go.tmpl", values: values);
    if (whole.error -> err) { return result\Result::<splice\Change>{ error = err }; }
    return result\Result::<splice\Change>{ value = splice\createFrom("price/price_suite_test.go", template: whole.value!) };
}

fun main(args: [str]) > void !> any {
    final cases = [
        Case{ name = "Round", fn = "Format", arg = "1.499", want = "1.50" },
        Case{ name = "Zero", fn = "Format", arg = "0", want = "0.00" },
    ];
    final file = suiteFile("std/examples/splice", cases: cases);
    if (file.error -> err) { throw err.message; }

    // plan renders the template; diff refuses a plan that holds a refusal.
    final plan = splice\plan([file.value!]);
    final preview = splice\diff(plan);
    if (preview.error -> err) { throw err.message; }
    std\print(preview.value!);

    if (args.len() > 0 and args[0] == "apply") {
        final done = splice\apply(plan);
        if (done.error -> err) { throw err.message; }
    }
}
```

### replace

A change replacing old with new in path. opts is a ReplaceOptions: count is once (the default: old must occur exactly once) or every (at least once); syntax is literal (the default) or regex, where old is an RE2 pattern and new expands $1 and ${name}. With every, old inside an occurrence of new is not replaced, so `a -> ab` applies once.

**Signature:** `splice\replace(path, old, new, [opts]) -> Change` - [source](https://github.com/egladman/magus/blob/main/std/splice.go)

| Parameter | Type             | Optional | Description |
| --------- | ---------------- | -------- | ----------- |
| `path`    | `string`         |          |             |
| `old`     | `string`         |          |             |
| `new`     | `string`         |          |             |
| `opts`    | `map[string]any` | yes      |             |

**Returns:** map[string]any

**Example:**

```buzz
import "splice";
import "std";

fun main(args: [str]) > void !> any {
    final change = splice\replace("std/examples/splice/testdata/rename/price/price.go", old: "Round", new: "RoundHalfUp", opts: splice\ReplaceOptions{ count = splice\ReplaceCount.every });
    final preview = splice\diff(splice\plan([change]));
    if (preview.error -> err) { throw err.message; }
    std\print(preview.value!);
}
```

### replaceFrom

A change replacing the one occurrence of old in path with template rendered for path. plan renders the template and refuses a render problem.

**Signature:** `splice\replaceFrom(path, old, template) -> Change` - [source](https://github.com/egladman/magus/blob/main/std/splice.go)

| Parameter  | Type             | Optional | Description |
| ---------- | ---------------- | -------- | ----------- |
| `path`     | `string`         |          |             |
| `old`      | `string`         |          |             |
| `template` | `map[string]any` |          |             |

**Returns:** map[string]any

**Example:**

```buzz
import "splice";
import "std";

fun main(args: [str]) > void !> any {
    final path = "std/examples/splice/render.buzz";
    final replacement = splice\templateValue("Rounded", encoding: "raw");
    final change = splice\replaceFrom(path, old: "Round", template: replacement);
    final preview = splice\diff(splice\plan([change]));
    if (preview.error -> err) { throw err.message; }
    std\print(preview.value!);
}
```

### replaceAcross

A change replacing old with new in every file of paths that holds it. A file with no match is skipped; plan refuses only when nothing matched anywhere. opts is a ReplaceOptions, as replace reads it.

**Signature:** `splice\replaceAcross(paths, old, new, [opts]) -> Change` - [source](https://github.com/egladman/magus/blob/main/std/splice.go)

| Parameter | Type             | Optional | Description |
| --------- | ---------------- | -------- | ----------- |
| `paths`   | `[]string`       |          |             |
| `old`     | `string`         |          |             |
| `new`     | `string`         |          |             |
| `opts`    | `map[string]any` | yes      |             |

**Returns:** map[string]any

### remove

A change removing the file or directory at path. A directory goes only when the same plan removes or moves away every entry under it and removes each nested directory by name; otherwise plan refuses it with EditDirNotEmpty. An absent path is refused with EditPathMissing. opts is a RemoveOptions: allow_missing accepts an absent path as a change the tree holds; recursive is not built and plan refuses it.

**Signature:** `splice\remove(path, [opts]) -> Change` - [source](https://github.com/egladman/magus/blob/main/std/splice.go)

| Parameter | Type             | Optional | Description |
| --------- | ---------------- | -------- | ----------- |
| `path`    | `string`         |          |             |
| `opts`    | `map[string]any` | yes      |             |

**Returns:** map[string]any

**Example:**

```buzz
import "splice";
import "std";

fun main(args: [str]) > void !> any {
    // The file is already gone, so the removal is refused unless absence is allowed.
    final change = splice\remove("std/examples/splice/testdata/retired/legacy/handler.go", opts: splice\RemoveOptions{ allowMissing = true });
    final preview = splice\diff(splice\plan([change]));
    if (preview.error -> err) { throw err.message; }
    std\print(preview.value!);
}
```

### move

Move the file from path to the destination, keeping its mode. Edits in the same plan can name either path and match the original contents in either order.

**Signature:** `splice\move(path, to) -> Change` - [source](https://github.com/egladman/magus/blob/main/std/splice.go)

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `path`    | `string` |          |             |
| `to`      | `string` |          |             |

**Returns:** map[string]any

### fix

One atomic change from a magus.splice/v1alpha1 Fix in ProtoJSON. Plan checks each relative path, sha256 digest, exact expected text and half-open range of one-based UTF-8 byte positions. Pass empty expected for insertion or empty replacement for deletion. Preview with diff and publish with apply under the lease.

**Signature:** `splice\fix(json) -> Change` - [source](https://github.com/egladman/magus/blob/main/std/splice.go)

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `json`    | `string` |          |             |

**Returns:** map[string]any

**Example:**

```buzz
import "splice";
import "std";

fun main(args: [str]) > void !> any {
    // Preview the exact proposal a tool would send for this file.
    final proposal = "\{\"api_version\":\"magus.splice/v1alpha1\",\"edits\":[\{" +
        "\"path\":\"std/examples/splice/testdata/greeting/greeting.go\"," +
        "\"digest\":\"sha256:a1605b80f671b6a81ec22aa50e75bd338b2c234b4327aa0b0dcb9ffc7c94161f\"," +
        "\"start\":\{\"line\":4,\"column\":10\},\"end\":\{\"line\":4,\"column\":15\}," +
        "\"expected\":\"hello\",\"replacement\":\"hi\"\}]\}";
    final plan = splice\plan([splice\fix(proposal)]);
    final preview = splice\diff(plan);
    if (preview.error -> err) { throw err.message; }
    std\print(preview.value!);
}
```

### rename

Rename a symbol by ID or unique name at its verified occurrences. Run at the workspace root. Missing or stale indexes, collisions and unverified sites refuse the plan.

**Signature:** `splice\rename(symbol, to) -> Change` - [source](https://github.com/egladman/magus/blob/main/std/rename.go)

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `symbol`  | `string` |          |             |
| `to`      | `string` |          |             |

**Returns:** map[string]any

### patch

A change applying a unified diff. Each file's hunks match by their context lines; line numbers are hints. Create, delete and rename headers are read.

**Signature:** `splice\patch(diff) -> Change` - [source](https://github.com/egladman/magus/blob/main/std/splice.go)

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `diff`    | `string` |          |             |

**Returns:** map[string]any

### jsonPatch

A change applying RFC 6902 operations to the JSON or YAML file at path, in order. Each ValueOp names its op, the JSON Pointer at as a list of tokens, fromAt for move and copy, and a value.

**Signature:** `splice\jsonPatch(path, ops) -> Change` - [source](https://github.com/egladman/magus/blob/main/std/splice.go)

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `path`    | `string` |          |             |
| `ops`     | `any`    |          |             |

**Returns:** map[string]any

### template

Read the template file at path and bind every interpolation to its value. values must name every interpolation and nothing else, and no value may be null. Reads through the fs read policy and writes nothing. The Result's error lists every problem in the file, one per line.

**Signature:** `splice\template(path, values) -> result\Result::<Template>` - [source](https://github.com/egladman/magus/blob/main/std/emit.go)

| Parameter | Type             | Optional | Description |
| --------- | ---------------- | -------- | ----------- |
| `path`    | `string`         |          |             |
| `values`  | `map[string]any` |          |             |

**Returns:** map[string]any

**Example:**

```buzz
import "splice";
import "std";

fun main(args: [str]) > void !> any {
    final values: {str: any} = { "name": "Lint", "word": "lint" };
    final bound = splice\template("std/examples/splice/testdata/scaffold/command.go.tmpl", values: values);
    if (bound.error -> err) { throw err.message; }
    final change = splice\createFrom("std/examples/splice/testdata/scaffold/commands/lint.go", template: bound.value!);
    final preview = splice\diff(splice\plan([change]));
    if (preview.error -> err) { throw err.message; }
    std\print(preview.value!);
}
```

### templateText

A template of static text, with no interpolation.

**Signature:** `splice\templateText(text) -> Template` - [source](https://github.com/egladman/magus/blob/main/std/emit.go)

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `text`    | `string` |          |             |

**Returns:** map[string]any

**Example:**

```buzz
import "splice";
import "std";

fun main(args: [str]) > void !> any {
    final change = splice\createFrom("std/examples/splice/testdata/new/header.go", template: splice\templateText("package price\n"));
    final preview = splice\diff(splice\plan([change]));
    if (preview.error -> err) { throw err.message; }
    std\print(preview.value!);
}
```

### templateValue

A template of one interpolation, written with the named encoding. An int, a double or a bool is written in its string form, as !s writes it. expression names the interpolation in a refusal.

**Signature:** `splice\templateValue(value, encoding, [expression]) -> Template` - [source](https://github.com/egladman/magus/blob/main/std/emit.go)

| Parameter    | Type     | Optional | Description |
| ------------ | -------- | -------- | ----------- |
| `value`      | `any`    |          |             |
| `encoding`   | `string` |          |             |
| `expression` | `string` | yes      |             |

**Returns:** map[string]any

**Example:**

```buzz
import "splice";
import "std";

fun main(args: [str]) > void !> any {
    final name = splice\templateValue("Lint", encoding: "ident", expression: "name");
    final change = splice\createFrom("std/examples/splice/testdata/new/name.go", template: splice\templateJoin([name, splice\templateText("\n")], sep: ""));
    final preview = splice\diff(splice\plan([change]));
    if (preview.error -> err) { throw err.message; }
    std\print(preview.value!);
}
```

### templateJoin

The templates in parts joined with sep between them. sep is static text, and sep "" is concatenation.

**Signature:** `splice\templateJoin(parts, sep) -> Template` - [source](https://github.com/egladman/magus/blob/main/std/emit.go)

| Parameter | Type     | Optional | Description |
| --------- | -------- | -------- | ----------- |
| `parts`   | `any`    |          |             |
| `sep`     | `string` |          |             |

**Returns:** map[string]any

**Example:**

```buzz
import "splice";
import "std";

fun main(args: [str]) > void !> any {
    final names = splice\templateJoin([splice\templateText("Build"), splice\templateText("Test")], sep: ", ");
    final change = splice\createFrom("std/examples/splice/testdata/new/names.txt", template: splice\templateJoin([names, splice\templateText("\n")], sep: ""));
    final preview = splice\diff(splice\plan([change]));
    if (preview.error -> err) { throw err.message; }
    std\print(preview.value!);
}
```

### render

The text template becomes as the file at path. path's extension picks the encodings through the workspace's spell languages; no file is read or written.

**Signature:** `splice\render(template, path) -> result\Result::<str>` - [source](https://github.com/egladman/magus/blob/main/std/emit.go)

| Parameter  | Type             | Optional | Description |
| ---------- | ---------------- | -------- | ----------- |
| `template` | `map[string]any` |          |             |
| `path`     | `string`         |          |             |

**Returns:** map[string]any

**Example:**

```buzz
import "../../../internal/emit/template/testdata/gen/example" as example;
import "std";

fun main(args: [str]) > void !> any {
    final names = example\Example{ valueFirst = "Round", valueSecond = "Zero" };
    final text = example\render(names, path: "price/names.go");
    if (text.error -> err) { throw err.message; }
    std\print(text.value!);
}
```

### plan

Render every template, resolve the changes against the tree and grade every file under the lease, writing nothing. Paths resolve against the working directory as fs paths do. Refusals, and changes the tree already holds, are fields of the plan.

**Signature:** `splice\plan(changes) -> Plan` - [source](https://github.com/egladman/magus/blob/main/std/splice.go)

| Parameter | Type  | Optional | Description |
| --------- | ----- | -------- | ----------- |
| `changes` | `any` |          |             |

**Returns:** map[string]any

**Example:**

```buzz
import "splice";
import "std";

fun main(args: [str]) > void !> any {
    final plan = splice\plan([
        splice\remove("std/examples/splice/testdata/retired/legacy/handler.go"),
        splice\remove("std/examples/splice/testdata/retired/legacy/missing.go"),
        splice\replace("std/examples/splice/testdata/greeting/greeting.go", old: "absent", new: "present"),
    ]);
    std\print("files={plan.files.len()} already={plan.already.len()} nothingToDo={plan.nothingToDo}");
    foreach (refusal in plan.refused) {
        std\print("refused {refusal.path}: {refusal.reason}");
    }
}
```

### diff

Render a plan as a unified diff. The Result carries the complete patch or the refusal. A created file diffs against nothing. opts is a DiffOptions: context is the unchanged lines around each hunk, 3 when null; paths limits the patch to those files.

**Signature:** `splice\diff(plan, [opts]) -> result\Result::<str>` - [source](https://github.com/egladman/magus/blob/main/std/splice.go)

| Parameter | Type             | Optional | Description |
| --------- | ---------------- | -------- | ----------- |
| `plan`    | `map[string]any` |          |             |
| `opts`    | `map[string]any` | yes      |             |

**Returns:** map[string]any

**Example:**

```buzz
import "splice";
import "std";

fun main(args: [str]) > void !> any {
    final plan = splice\plan([
        splice\replace("std/examples/splice/testdata/rename/price/price.go", old: "Round", new: "RoundHalfUp", opts: splice\ReplaceOptions{ count = splice\ReplaceCount.every }),
        splice\replace("std/examples/splice/testdata/greeting/greeting.go", old: "hello", new: "hi"),
    ]);
    final preview = splice\diff(plan, opts: splice\DiffOptions{ context = 1 });
    if (preview.error -> err) { throw err.message; }
    std\print(preview.value!);
}
```

### apply

Plan the changes again and publish each file. A refusal prevents publication. A write failure triggers restoration of preceding writes and the Result reports any restoration failure. A plan whose every change the tree holds succeeds and writes nothing. A failed apply also fails the magus buzz run, read or not, outside test blocks.

**Signature:** `splice\apply(plan) -> result\Result::<Applied>` - [source](https://github.com/egladman/magus/blob/main/std/splice.go)

| Parameter | Type             | Optional | Description |
| --------- | ---------------- | -------- | ----------- |
| `plan`    | `map[string]any` |          |             |

**Returns:** map[string]any

**Example:**

```buzz
import "splice";
import "std";

fun main(args: [str]) > void !> any {
    final change = splice\replace("std/examples/splice/testdata/greeting/greeting.go", old: "hello", new: "hi");
    final plan = splice\plan([change]);
    final preview = splice\diff(plan);
    if (preview.error -> err) { throw err.message; }
    std\print(preview.value!);

    // Run with "apply" to write the fixture; the default only previews.
    if (args.len() > 0 and args[0] == "apply") {
        final done = splice\apply(plan);
        if (done.error -> err) { throw err.message; }
        std\print("written={done.value!.written.len()}");
    }
}
```

