### Added

- **`splice` writes files from code templates with typed interpolations.**
  `splice\template` reads a template file and binds its interpolations.
  `splice\templateText`, `splice\templateValue` and `splice\templateJoin` build templates
  in Buzz. `splice\render` returns a template as the text of an output path.
- **`splice\createFrom` and `splice\replaceFrom` plan a template as a new file or a
  replacement.** `splice\plan` renders them beside other changes, `splice\diff` previews
  and `splice\apply` writes. Run `magus buzz std/examples/splice/create-from.buzz` to
  preview one.
- **Codes MGS1064 to MGS1079 name each template, value and plan refusal.** Each has a
  page under
  [diagnostic codes](https://eli.gladman.cc/magus/reference/codes/magusfile/MGS1064/).
