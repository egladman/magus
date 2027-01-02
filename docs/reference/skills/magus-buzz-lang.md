---
title: magus-buzz-lang
generated_from: internal/agent/skills/magus-buzz-lang/SKILL.md
description: "Write, fix and debug Buzz, the statically typed language of magusfile.buzz, spells and `magus buzz` scripts."
tags: [agents, skills, magus-buzz-lang]
---

# magus-buzz-lang

Write, fix and debug Buzz, the statically typed language of magusfile.buzz, spells and `magus buzz` scripts. Use BEFORE writing or editing any .buzz file or a `magus buzz -e` snippet; when a Buzz check or run fails (a BZZ code, `expected '=', got ':'`, `argument 2 must be labeled`, `not allowed at the top level`, `null is not callable`); and for any one-off script in a magus workspace, since Buzz is already installed with the host modules (fs, json, yaml, http, template, vcs). Carries the syntax that differs from TypeScript, Go and Python, every built-in method, a reference script, and the check-fix-run loop. Do NOT use to review existing Buzz (magus-buzz-review).

Install the catalog with its provenance stamps so `magus doctor` can check for changes.

```sh
magus agent install .claude/skills
```

## What an installed copy carries

`magus agent install` writes this frontmatter above the body. `magus doctor` reads it to report whether your installed skills are current.

| field | value |
| --- | --- |
| `license` | `GPL-3.0-or-later` |
| `compatibility` | `any-agent` |
| `source` | `magus` |
| `skill-stamp-format` | `magus.skill-stamp/v1alpha1` |
| `knowledge-api-version` | `magus.knowledge/v1alpha1` |
| `skill-content` | `d1510edaae56` |
| `skill-variant` | `short` |

The `skill-content` digest covers the source of this skill and its reference.

## SKILL.md

```sh
magus agent install --tar | tar -xO -f - magus-buzz-lang/SKILL.md
```

````markdown
# Writing Buzz

Buzz small, statically typed scripting language. It looks like TypeScript or
Swift and in no model's training data, so code written from habit parses often
enough to mislead. Work in this order: copy shapes on this page,
check, fix first error, run.

[Details](reference.md#writing-buzz)

## loop

```sh
magus buzz --check script.buzz    # parse and type-check: every error, nothing runs
magus buzz script.buzz a b        # run it: magus calls main(args) for you
magus buzz -t script.buzz         # run its test "..." {} blocks
magus buzz -e 'import "std"; std\print(1);'    # inline: needs no main; files and stdin still do
```

1. Run `--check` after every edit. Fix FIRST error, then check again;
   later errors often echoes of it.
2. clean check not working script. checker reports unknown method and `len(xs)`, but not
   write into map or object declared without `mut`: fails only when run, no line number. Run
   script, or its tests, before calling it done.
3. `null is not callable` at run time means you called method or function that
   does not exist. Look it up in Built-in methods table below.

[Details](reference.md#the-loop)

## One script with every common shape

Copy from this. Every line checks and runs.

```buzz
import "std";
import "fs";
import "encoding/json";

object Rect {
    width: int,
    height: int = 1,

    fun area() > int {
        return this.width * this.height;
    }
}

enum Level { low, high }

fun firstEven(numbers: [int]) > int? {
    foreach (n in numbers) {
        if (n % 2 == 0) {
            return n;
        }
    }
    return null;
}

fun parsePort(text: str) > int !> str {
    final port = std\parseInt(text);
    if (port == null or port! < 1) {
        throw "invalid port: {text}";
    }
    return port!;
}

fun main(args: [str]) > void !> any {
    final rect = Rect{ width = 2, height = 3 };
    std\print("area={rect.area()} args={args.len()}");

    final names = mut ["b", "a"];
    names.append("c");
    names.sort(fun (left: str, right: str) > bool => left < right);
    final doubled = [1, 2].map(fun (index: int, n: int) > int => n * 2);

    final counts = mut {"apple": 1};
    counts["pear"] = (counts["pear"] ?? 0) + 1;
    foreach (name, count in counts) {
        std\print("{name}={count}");
    }

    for (var i = 0; i < 3; i = i + 1) {
        if (i == 0) {
            continue;
        } else if (i == 1 and names.len() > 0) {
            std\print("first={names[0]}");
        }
    }

    final label = if (doubled.len() > 1) "many" else "few";
    final found = firstEven([1, 3, 4]);
    if (found -> even) {
        std\print("even={even} label={label}");
    }

    final port = parsePort("x") catch 0;
    try {
        parsePort("-1");
    } catch (err: str) {
        std\print("caught: {err}");
    }

    final doc = json\parse(`{"qty": 2, "tags": ["a"]}`);
    final qty: int = std\toInt(doc["qty"]);
    std\print("qty={qty} port={port} level={Level.high.value}");

    foreach (path in fs\glob("*.buzz")) {
        std\print(fs\basename(path.value));
    }
}
```

Do not add `main();` line: magus already calls `main`, so script would run
twice.

[Details](reference.md#one-script-with-every-common-shape)

## Coming from TypeScript, Go, Python or Swift

Each row observed mistake, what Buzz wants, and what you see. "nothing" means
checker accepts it and result wrong.

you write: Buzz; you see
`let x = 1;` `const y = 2;`: `var x = 1;` `final y = 2;`; `undefined: let`
`function f(n: number): number`: `fun f(n: int) > int`; `expected '{', got ':'`
`f(a, b)`: `f(a, b: b)`: every argument after first labeled with its parameter name; `argument 2 must be labeled`
`std.print(x)`: `std\print(x)`: module member takes BACKSLASH; nothing; it runs here, but it not Buzz
`print(x)`, `len(xs)`, `parseInt(s)`: `std\print(x)`, `xs.len()`, `std\parseInt(s)`; `undefined: parseInt`, but `undefined variable "len"` only at run time
`cond ? a : b`: `if (cond) a else b`; `unexpected token`
`elif`: `else if`; `undefined: elif`
`a && !b`, `a || b`: `a and !b`, `a or b`; `unexpected token`
`i++`: `i += 1;` or `i = i + 1;`; `unexpected token`
`while x < 3 {`: `while (x < 3) {`; `expected '(', got identifier`
`for (x of xs)`, `for (x in xs)`: `foreach (x in xs)`, `foreach (i, x in xs)`, `foreach (k, v in map)`; `expected ';', got 'in'`
`struct P { x: int; }`, `class`: `object P { x: int, y: int = 0, fun m() > int { ... } }`; `expected '=', got ':'`
`P{ x: 1 }`, `new P(1)`: `P{ x = 1 }`; `expected '=', got ':'`
`x => x * 2`: `fun (index: int, x: int) > int => x * 2`: list callbacks receive (index, element); `expected ')', got '=>'`
`throw new Error("bad")`: `throw "bad";` in function declared `> T !> str`; `undefined: new`
`catch (e)`, `catch (str e)`: `catch (e: str)`; `"str" is a reserved word`
`"n=${n}"`: `"n={n}"`; nothing: it prints `n=$3`
`n.toString()`, `s.contains(t)`, `xs.push(v)`: `"{n}"`, `s.indexOf(t) != null`, `xs.append(v)`; `null is not callable` at run time
`s[0:3]`, `s.slice(0, 3)`: `s.sub(0, len: 3)`; `expected ']', got ':'`
`var xs: [str] = [];` then `xs.append`: `final xs: mut [str] = mut [];`; `requires a mutable list: declare it with mut`
`final m = {"a": 1};` then `m["b"] = 2`: `final m = mut {"a": 1};`, or `final m: mut {str: int} = mut {};`; `cannot mutate immutable map` at run time
`final c = Counter{};` then method that assigns `this.n`: `final c = mut Counter{};`; `cannot mutate immutable object` at run time
`return null;` from `> int`: declare `> int?`; unwrap with `?? fallback`, `if (x -> v)`, or `x!`; nothing
`x = 2;` after `final x = 1;`: `var x = 1;`; `cannot assign to final "x"`
`if` or `for` at top of file: put it in `main`, except `magus buzz -e`; `not allowed at the top level`
call to `fs\...`, `json\parse`, ... in plain function: declare function `!> any`, or end call with `catch fallback`; `[BZZ1006] call may raise but is neither declared with !> nor caught`
`import "json";`: `import "encoding/json";` (also yaml, toml, csv, xml, base64, hex, url, ini); `module not found`
`total + doc["qty"]` with doc from JSON: `std\toInt(doc["qty"])`: JSON numbers `double`; `expected int, got double` at run time
`json\parse(text).items`: `doc["items"]`, or typed binding first: `final rows: [any] = json\parse(text);`; `` `any` is not field accessible ``
`p.endsWith(".txt")` on `fs\glob` result: `p.value.endsWith(".txt")`: glob yields `Path`, not `str`; `object Path has no field or method`
name like `out`, `type`, `from`, `match`, `obj`, `str`: another name; `is a reserved word and cannot be used as a name`

[Details](reference.md#coming-from-typescript-go-python-or-swift)

## Create and edit Go or TypeScript with Splice

Set `dir` to the `script` directory beside this SKILL.md. From a workspace
with the destination language's spell, preview a new file in an empty directory.
The Go example declares package `example`.

```sh
magus buzz "$dir/author_source.buzz" -- "$dir" greeting.go Greeting 'Hello "world"'
magus buzz "$dir/author_source.buzz" -- "$dir" greeting.ts greeting 'Hello "world"'
```

To write a reviewed change, insert `--apply` immediately after `--`.
Put all flags before the directory. To preview an edit, supply `--old`.
Splice looks for one exact copy of the old declaration, including its newline.

```sh
magus buzz "$dir/author_source.buzz" -- --old 'Hello "world"' "$dir" greeting.go Greeting Welcome
magus buzz "$dir/author_source.buzz" -- --old 'Hello "world"' "$dir" greeting.ts greeting Welcome
```

Open `example.go.tmpl` or `example.ts.tmpl` beside the script. The first
line declares the interpolation delimiter. `splice\template` binds the names. The destination
extension tells `splice\plan` how to check `:ident` and quote `:string` for
`splice\createFrom` and `splice\replaceFrom`. Run the project's checks after applying.

`splice\apply` returns a `Result`: `throw` its `.error` in `main`. A failed apply fails
the run even unread, so ask about a refusal with `splice\plan(...).refused`.

## Built-in methods

Values have these methods; anything else `null is not callable` at run time.

on: methods
`str`: `len`, `upper`, `lower`, `trim`, `startsWith`, `endsWith`, `indexOf` (returns `int?`), `split`, `sub(start, len: n)`, `replace(old, with: new)` (every occurrence), `repeat`, `byte`, `utf8Len`, `encodeBase64`, `decodeBase64`, `hex`, `bin`
list: `len`, `append`, `insert(i, value: v)`, `remove`, `pop`, `indexOf`, `join`, `sub`, `forEach`, `map`, `filter`, `reduce(fn, initial: v)`, `sort(fn)` (in place, needs `mut`), `reverse`, `fill`, `clone`, `cloneMutable`
map: `len`, `size`, `keys`, `values`, `hasKey`, `remove`, `forEach`, `map`, `filter`, `reduce`, `sort`, `diff`, `intersect`, `clone`, `cloneMutable`
`std\`: `print`, `assert(cond, message: m)`, `parseInt`, `parseDouble` (both return null on bad input), `toInt`, `toDouble`, `char`, `random`, `panic`

List callbacks take index first: `map` and `filter` get `(index, element)`,
`reduce` gets `(index, element, accumulator)`. `sort` gets `(a, b)` and returns
`a < b`. `keys()` returns immutable list; `.cloneMutable()` it before sorting.

[Details](reference.md#built-in-methods)

## Host modules: ask, never guess

Import the declared path, e.g. `import "fs";` or `import "termkit/recorder";`.
Go ports: check generated signature and a working caller. Follow method bodies.
An `extern fun` calls Go. A translated body runs in Buzz.

```sh
magus describe modules -o name    # every module a script can import
magus describe module fs          # each method's doc and Signature
```

parameter names in Signature ARE labels: `fs\writeFile(path, content)`
is called `fs\writeFile(target, content: text)`. Brackets mark optional parameter.
variadic one (`fs\join(parts...)`) accepts any label: `fs\join(dir, name: file)`.
name module lacks fails check with `[BZZ1007] module fs has no member`.

WRONG: `strings\toLower(s)`, `json\encode(v)`, `path\join(a, b)`.
CORRECT: `s.lower()`, `json\stringify(v)`, `fs\join(a, name: b)`.

### Calling magus from script

`magus` host module too: it needs `import "magus";`. Ask workspace through it,
not by running binary as subprocess.

```buzz
import "std";
import "magus";

fun main(args: [str]) > void !> any {
    foreach (f in magus\describe.file(["MAGUS.md"]).files) {
        std\print("{f.path}: {f.role}");
    }
}
```

`magus\describe.<noun>` returns typed record `magus describe <noun> -o json` prints.
`magus\cmd(sub, args: [...])` runs any other subcommand. Members that declare into
loaded workspace (`magus\project`, provider selections) exist only in magusfile;
anywhere else they raise [MGS1022](https://eli.gladman.cc/magus/reference/codes/magusfile/MGS1022/).

[Details](reference.md#host-modules-ask-never-guess)

## Test what you write

```buzz
import "std";

fun slugify(text: str) > str {
    return text.trim().lower().replace(" ", with: "-");
}

test "slugify hyphenates" {
    std\assert(slugify("Hello World") == "hello-world", message: "two words");
}
```

`magus buzz -t file.buzz` prints `ok` or `fail` per block and summary line.

- Do not test `magusfile.buzz` itself. Move logic worth testing into spell or
  sibling module and test that.
- Test module magusfile imports with
  `magus buzz -t --embedded render.buzz`, since magusfile's imports parse
  embedded, not strict.

[Details](reference.md#test-what-you-write)

## Where Buzz code belongs

- one-off standalone `.buzz` file run with `magus buzz`.
- Work workspace repeats goes in target in `magusfile.buzz`.
  Targets take `(ctx: magus\Context, args: [str])`.
- tool adapter spell, so every project of that type gets its ops.

Reviewing Buzz rather than writing it: magus-buzz-review.

[Details](reference.md#where-buzz-code-belongs)
````

## reference.md

```sh
magus agent install --tar | tar -xO -f - magus-buzz-lang/reference.md
```

````markdown
# magus-buzz-lang reference

## Contents

- Writing Buzz
- The loop
- One script with every common shape
- Coming from TypeScript, Go, Python or Swift
- Built-in methods
- Host modules: ask, never guess
- Test what you write
- Where Buzz code belongs

## Writing Buzz

Buzz is a small, statically typed scripting language. It looks like TypeScript or
Swift and is in no model's training data, so code written from habit parses often
enough to mislead. Measured on 42 short programs written the
way a TypeScript, Go or Python author would: the checker rejected 22, and of the 20
it accepted, 6 failed or printed the wrong thing when run, and every one that called
its own `main()` ran twice. Work in this order: copy the shapes on this page,
check, fix the first error, run.

## The loop

```sh
magus buzz --check script.buzz    # parse and type-check: every error, nothing runs
magus buzz script.buzz a b        # run it: magus calls main(args) for you
magus buzz -t script.buzz         # run its test "..." {} blocks
magus buzz -e 'import "std"; std\print(1);'    # inline: needs no main; files and stdin still do
```

1. Run `--check` after every edit. Fix the FIRST error, then check again:
   a parse error early in a file produces later errors that are only echoes of it.
2. A clean check is not a working script. The checker reports an unknown method and a
   free function like `len(xs)`, but it does not yet see a write into a map or object
   declared without `mut`. That fails only when run, with no line number. Run the
   script, or its tests, before calling it done.
3. `null is not callable` at run time means you called a method or function that
   does not exist. Look it up in the Built-in methods table below.

## One script with every common shape

Copy from this. Every line checks and runs.

```buzz
import "std";
import "fs";
import "encoding/json";

object Rect {
    width: int,
    height: int = 1,

    fun area() > int {
        return this.width * this.height;
    }
}

enum Level { low, high }

fun firstEven(numbers: [int]) > int? {
    foreach (n in numbers) {
        if (n % 2 == 0) {
            return n;
        }
    }
    return null;
}

fun parsePort(text: str) > int !> str {
    final port = std\parseInt(text);
    if (port == null or port! < 1) {
        throw "invalid port: {text}";
    }
    return port!;
}

fun main(args: [str]) > void !> any {
    final rect = Rect{ width = 2, height = 3 };
    std\print("area={rect.area()} args={args.len()}");

    final names = mut ["b", "a"];
    names.append("c");
    names.sort(fun (left: str, right: str) > bool => left < right);
    final doubled = [1, 2].map(fun (index: int, n: int) > int => n * 2);

    final counts = mut {"apple": 1};
    counts["pear"] = (counts["pear"] ?? 0) + 1;
    foreach (name, count in counts) {
        std\print("{name}={count}");
    }

    for (var i = 0; i < 3; i = i + 1) {
        if (i == 0) {
            continue;
        } else if (i == 1 and names.len() > 0) {
            std\print("first={names[0]}");
        }
    }

    final label = if (doubled.len() > 1) "many" else "few";
    final found = firstEven([1, 3, 4]);
    if (found -> even) {
        std\print("even={even} label={label}");
    }

    final port = parsePort("x") catch 0;
    try {
        parsePort("-1");
    } catch (err: str) {
        std\print("caught: {err}");
    }

    final doc = json\parse(`{"qty": 2, "tags": ["a"]}`);
    final qty: int = std\toInt(doc["qty"]);
    std\print("qty={qty} port={port} level={Level.high.value}");

    foreach (path in fs\glob("*.buzz")) {
        std\print(fs\basename(path.value));
    }
}
```

Do not add a `main();` line: magus already calls `main`, so the script would run
twice. A script with no `main` runs its top-level statements instead, but
top-level code may only declare things and call functions; `if`, `for` and `while`
belong inside a function.

## Coming from TypeScript, Go, Python or Swift

Each row is an observed mistake, what Buzz wants, and what you see. "nothing" means
the checker accepts it and the result is wrong.

| you write | Buzz | you see |
| --- | --- | --- |
| `let x = 1;` `const y = 2;` | `var x = 1;` `final y = 2;` | `undefined: let` |
| `function f(n: number): number` | `fun f(n: int) > int` | `expected '{', got ':'` |
| `f(a, b)` | `f(a, b: b)`: every argument after the first is labeled with its parameter name | `argument 2 must be labeled` |
| `std.print(x)` | `std\print(x)`: a module member takes a BACKSLASH | nothing; it runs here, but it is not Buzz |
| `print(x)`, `len(xs)`, `parseInt(s)` | `std\print(x)`, `xs.len()`, `std\parseInt(s)` | `undefined: parseInt`, but `undefined variable "len"` only at run time |
| `cond ? a : b` | `if (cond) a else b` | `unexpected token` |
| `elif` | `else if` | `undefined: elif` |
| `a && !b`, `a \|\| b` | `a and !b`, `a or b` | `unexpected token` |
| `i++` | `i += 1;` or `i = i + 1;` | `unexpected token` |
| `while x < 3 {` | `while (x < 3) {` | `expected '(', got identifier` |
| `for (x of xs)`, `for (x in xs)` | `foreach (x in xs)`, `foreach (i, x in xs)`, `foreach (k, v in map)` | `expected ';', got 'in'` |
| `struct P { x: int; }`, `class` | `object P { x: int, y: int = 0, fun m() > int { ... } }` | `expected '=', got ':'` |
| `P{ x: 1 }`, `new P(1)` | `P{ x = 1 }` | `expected '=', got ':'` |
| `x => x * 2` | `fun (index: int, x: int) > int => x * 2`: list callbacks receive (index, element) | `expected ')', got '=>'` |
| `throw new Error("bad")` | `throw "bad";` in a function declared `> T !> str` | `undefined: new` |
| `catch (e)`, `catch (str e)` | `catch (e: str)` | `"str" is a reserved word` |
| `"n=${n}"` | `"n={n}"` | nothing: it prints `n=$3` |
| `n.toString()`, `s.contains(t)`, `xs.push(v)` | `"{n}"`, `s.indexOf(t) != null`, `xs.append(v)` | `null is not callable` at run time |
| `s[0:3]`, `s.slice(0, 3)` | `s.sub(0, len: 3)` | `expected ']', got ':'` |
| `var xs: [str] = [];` then `xs.append` | `final xs: mut [str] = mut [];` | `requires a mutable list: declare it with mut` |
| `final m = {"a": 1};` then `m["b"] = 2` | `final m = mut {"a": 1};`, or `final m: mut {str: int} = mut {};` | `cannot mutate immutable map` at run time |
| `final c = Counter{};` then a method that assigns `this.n` | `final c = mut Counter{};` | `cannot mutate immutable object` at run time |
| `return null;` from `> int` | declare `> int?`; unwrap with `?? fallback`, `if (x -> v)`, or `x!` | nothing |
| `x = 2;` after `final x = 1;` | `var x = 1;` | `cannot assign to final "x"` |
| `if` or `for` at the top of a file | put it in `main`; only `magus buzz -e` allows top-level statements | `not allowed at the top level` |
| a call to `fs\...`, `json\parse`, ... in a plain function | declare the function `!> any`, or end the call with `catch fallback` | `[BZZ1006] call may raise but is neither declared with !> nor caught` |
| `import "json";` | `import "encoding/json";` (also yaml, toml, csv, xml, base64, hex, url, ini) | `module not found` |
| `total + doc["qty"]` with doc from JSON | `std\toInt(doc["qty"])`: JSON numbers are `double` | `expected int, got double` at run time |
| `json\parse(text).items` | `doc["items"]`, or a typed binding first: `final rows: [any] = json\parse(text);` | `` `any` is not field accessible `` |
| `p.endsWith(".txt")` on a `fs\glob` result | `p.value.endsWith(".txt")`: glob yields `Path`, not `str` | `object Path has no field or method` |
| a name like `out`, `type`, `from`, `match`, `obj`, `str` | another name | `is a reserved word and cannot be used as a name` |

Reserved words that cannot be any binding, parameter or field name: `out`,
`from`, `match`, `pat`, `fib`, `rg`, `obj`, `ud`, `zdef`, `typeof`, `type`,
`protocol`, `static`, `extern`, `double`, `any`, `Function`, `int`, `str`, `bool`,
`void`. `test` is NOT reserved: every magus target set defines `export fun
test(...)`. A local named after a module or a builtin (`map`, `len`, `fs`) is not
an error; it SHADOWS the name, and a later call through it dies with `null is not
callable`.

Strings are indexed by BYTE: `s.sub(0, len: 8)` can cut a multi-byte character in
half, and `s.len()` counts bytes. Integer division truncates (`7 / 2` is `3`), and
`//` starts a comment, never an operator.

A multiline string is backticks. Use it for JSON, regexes and Mustache templates, since
its quotes need no escaping:

```buzz
template\render(`Hello {{name}}!`, data: {"name": "world"});
```

## Built-in methods

Values have these methods; anything else is `null is not callable` at run time.

| on | methods |
| --- | --- |
| `str` | `len`, `upper`, `lower`, `trim`, `startsWith`, `endsWith`, `indexOf` (returns `int?`), `split`, `sub(start, len: n)`, `replace(old, with: new)` (every occurrence), `repeat`, `byte`, `utf8Len`, `encodeBase64`, `decodeBase64`, `hex`, `bin` |
| list | `len`, `append`, `insert(i, value: v)`, `remove`, `pop`, `indexOf`, `join`, `sub`, `forEach`, `map`, `filter`, `reduce(fn, initial: v)`, `sort(fn)` (in place, needs `mut`), `reverse`, `fill`, `clone`, `cloneMutable` |
| map | `len`, `size`, `keys`, `values`, `hasKey`, `remove`, `forEach`, `map`, `filter`, `reduce`, `sort`, `diff`, `intersect`, `clone`, `cloneMutable` |
| `std\` | `print`, `assert(cond, message: m)`, `parseInt`, `parseDouble` (both return null on bad input), `toInt`, `toDouble`, `char`, `random`, `panic` |

List callbacks take the index first: `map` and `filter` get `(index, element)`,
`reduce` gets `(index, element, accumulator)`. `sort` gets `(a, b)` and returns
`a < b`. `keys()` returns an immutable list; `.cloneMutable()` it before sorting.

## Host modules: ask, never guess

Import the declared path, e.g. `import "fs";` or `import "termkit/recorder";`.
Read the generated signature and a working caller before translating Go.
A ported function body runs in Buzz. An `extern fun` has a Buzz signature and
executes its registered Go implementation. Follow receiver methods too.
The body of `Pace.hold` forwards its receiver and arguments to a Go-backed extern.

Construct the typed record with `final pace = recorder\Pace{last = 1.5};` and
call `pace.hold(0, count: 1, added: 0)`. The free function
`recorder\animate(segments, width: w, height: h, pace: pace, theme: theme)`
accepts typed Pace and Theme records. Its return type is `result\Result::<str>`.
Import `"result"` when naming or constructing that type, as in
`result\Result::<str>{value = "ok"}`. For a generated enum, use its declared
case, e.g. `progress\ColumnName.fill` after `import "termkit/progress";`.
Check `rendered.error != null` before
reading `rendered.value`. A failed render carries its message in
`rendered.error!.message`. Compare successful output and an invalid input with
the Go original when porting a body.

```sh
magus describe modules -o name    # every module a script can import
magus describe module fs          # each method's doc and Signature
```

The parameter names in a Signature ARE the labels: `fs\writeFile(path, content)` is
called `fs\writeFile(target, content: text)`. Brackets mark an optional parameter. A
variadic one (`fs\join(parts...)`) accepts any label: `fs\join(dir, name: file)`. A
name the module lacks fails the check with `[BZZ1007] module fs has no member`.

WRONG: `strings\toLower(s)`, `json\encode(v)`, `path\join(a, b)`.
CORRECT: `s.lower()`, `json\stringify(v)`, `fs\join(a, name: b)`.

Escalate deliberately:

| question | where |
| --- | --- |
| what a module offers, what a method takes and RETURNS | `magus describe module <name>`, generated from the bindings |
| how a feature works: error sets, fibers, generics, the sandbox | the magus-upstream-docs skill |
| what THIS workspace declares (targets, spells, projects) | the magus-query skill |

### Calling magus from a script

`magus` is a host module too: it needs `import "magus";`. Ask the workspace through it,
not by running the binary as a subprocess: the call is
in-process, version-pinned, and has no argument quoting to get wrong.

```buzz
import "std";
import "magus";

fun main(args: [str]) > void !> any {
    foreach (f in magus\describe.file(["MAGUS.md"]).files) {
        std\print("{f.path}: {f.role}");
    }
}
```

`magus\describe.<noun>` returns the typed record `magus describe <noun> -o json` prints.
`magus\cmd(sub, args: [...])` runs any other subcommand. Members that declare into a
loaded workspace (`magus\project`, the provider selections) exist only in a magusfile;
anywhere else they raise [MGS1022](https://eli.gladman.cc/magus/reference/codes/magusfile/MGS1022/).

## Test what you write

```buzz
import "std";

fun slugify(text: str) > str {
    return text.trim().lower().replace(" ", with: "-");
}

test "slugify hyphenates" {
    std\assert(slugify("Hello World") == "hello-world", message: "two words");
}
```

`magus buzz -t file.buzz` prints `ok` or `fail` per block and a summary line.

- Do not test `magusfile.buzz` itself: it is configuration, so a test of it
  tests your configuration, not your logic. Move logic worth testing into a spell or a
  sibling module and test that.
- Test a module a magusfile imports with
  `magus buzz -t --embedded render.buzz`, because a magusfile's imports
  parse embedded rather than strict, and testing under the strict default would judge
  the module by a mode it never runs in.

## Where Buzz code belongs

- A one-off is a standalone `.buzz` file run with `magus buzz`. Before
  writing one from nothing, look for a script the workspace keeps to copy.
- Work the workspace repeats goes in a target in `magusfile.buzz`, so it is
  cached, sandboxed and affected-tracked; a script re-runs from scratch every time.
  Targets take `(ctx: magus\Context, args: [str])`.
- A tool adapter is a spell, so every project of that type gets its ops.

Reviewing Buzz rather than writing it: magus-buzz-review.
````

