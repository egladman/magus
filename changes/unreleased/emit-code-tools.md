### Added

- `emit\patch` renders a template for an existing file and returns a literal replacement. Pass its successful `EditChange` to `splice\plan` alongside creations or other replacements to preview and apply them together.

  ```buzz
  final name = emit\interpolation("billing", encoding: "ident");
  final patch = emit\patch("main.go", old: "oldname", replacement: name);
  if (patch.error == null) {
      final plan = splice\plan([patch.value!, splice\create("NOTICE", content: "Billing\n")]);
      final applied = splice\apply(plan);
  }
  ```
