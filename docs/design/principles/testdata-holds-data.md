---
title: A testdata folder holds data
order: 48
description: Test data is JSON, JSON Lines, YAML or text. The program that loads it sits in a folder beside testdata, and a project that reads code as its input says so in its own analyzers.yaml.
tags: [design, principle, testing, analyzer]
---

# A testdata folder holds data

Test data is something a test reads: JSON, JSON Lines, YAML or plain text. A test
in any language can load it, and a reader can see what a case holds without
running anything. Once a program moves in, the values are wherever the program
puts them. The folder's name also hides it, because Go tools and most linters
skip `testdata`, so nobody formats, checks or tests that program.

The program that loads the data may still be needed. It goes in a folder beside
`testdata`, such as `testprogram/`, where every other check sees it. A `gen`
folder works the same way: its name promises that nobody wrote the files by hand.

Some projects read code. An interpreter's tests feed it programs, and a linter's
tests feed it source with mistakes in it. There the code is the data, and the
project says so in its own `analyzers.yaml`, with the folder, the extensions and a
reason. A project with no entry gets none. Files that run need a second word in
that entry, `programs` or `tests`, because a program that drives a test looks the
same as one that is a test's input.

## Enforced by

- `testdata-holds-no-code` reports each source file under a `testdata` folder, in
  every language a magus spell claims. A test fails when a spell claims an
  extension that the analyzer does not know.
- An entry that covers no file fails, and so does one with no reason.
- Nothing can tell whether a file under an entry with `holds: [programs]` is input
  or a driver. That part rests on review.
- This repository does not run the analyzer yet. Its `analyzers.yaml` files hold no
  entries, and five programs still sit under `testdata`.

## Good

`checkout/testdata/orders.json` holds the cases, and
`checkout/testprogram/load_orders.buzz` reads them. A project whose input is code
says so:

```yaml
testdata-holds-no-code:
  settings:
    input:
      - folder: testdata/scripts
        extensions: [buzz]
        holds: [programs]
        reason: the interpreter's tests run these scripts
```

## Bad

```buzz
// checkout/testdata/orders.buzz
fun main(args: [str]) > void {
    total([{"item": "tea", "count": 2}, {"item": "cup", "count": 1}]);
}
```

The cases are inside a program. A test in another language cannot read them, and
no check looks at the program.

## See also

- [A file a person edits is YAML](a-file-a-person-edits-is-yaml.md)
- [Behavior is code, facts are data](behavior-is-code-facts-are-data.md)
- [How the linters work](../../concepts/linters.md)
