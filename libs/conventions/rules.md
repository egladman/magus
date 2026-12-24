# Go analyzer catalog

| Linter          | Reports                                                                                                                                                                                     |
| --------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `hostagnostic`  | a line of non-test source naming an agent host outside a filesystem path                                                                                                                    |
| `hostvocab`     | a host's tool name (`"Read"`, `"Bash"`) as a string literal in guard code                                                                                                                   |
| `ruletext`      | guard rule text (`"magus workspace:"`) in the guard's CLI half                                                                                                                              |
| `accessorclone` | an exported accessor returning its own slice or map instead of `slices.Clone`, `maps.Clone` or an iterator; today's cases sit in the module's `analyzers.yaml` baseline, which only shrinks |
| `clikitmain`    | a main package that parses its command line by hand: a `flag` definition or parse, or a read of `os.Args`; today's cases sit in `analyzers.yaml`, which only shrinks                        |
| `asciistrings`  | a typographic glyph in a string literal of a listed user-facing file                                                                                                                        |
| `benchbeside`   | an `// optimization:` comment or a `Cache`/`Memo` type in a package whose tests hold no benchmark                                                                                           |
| `closedswitch`  | a switch over a named type with declared constants that misses a member or keeps a default arm                                                                                              |
| `stutter`       | an exported package-level name opening with its package's name                                                                                                                              |
| `filenames`     | a Go file name segment that splits into two segments the tree uses as file names                                                                                                            |
| `nameoutput`    | a `case outputName:` arm that does not render through an emitter                                                                                                                            |
| `namewords`     | a function or method name, exported or not, ending in a word `namewords/refused-words.yaml` refuses (`At`, `To`, `From`, `For`, `Of`) or using a listed short form (`Src`, `Ctx`); a method an interface outside the module requires is exempt, and today's cases sit in `analyzers.yaml`, which only shrinks |
| `testisolation` | a test binary linking the runtime-directory package with no isolating `TestMain`                                                                                                            |
| `globalrestore` | a test assigning a configured package-level variable with no `t.Cleanup` or `defer` restoring it                                                                                            |
| `fieldwise`     | a test asserting every field of a struct one at a time instead of comparing the whole value once                                                                                            |
| `providerio`    | Go source outside an allowlist reaching toward a CI/VCS provider (an HTTP client, or a provider SDK import)                                                                                 |
| `diagmsg`       | a diagnostic that runs long, stacks reasons, names two commands or opens with a one- to three-word tag                                                                                      |
| `errmsg`        | an error joining clauses, misplacing `%w` or naming the wrong origin, or an error's text in a log record                                                                                    |
| `stderrprint`   | a write to `os.Stderr` outside a usage function and the display, which the verbosity flags never see                                                                                        |
| `inlineliteral` | a private function a change touches that returns one literal value (a builder, a literal, a getter) and has few use sites                                                                   |
| `passthrough`   | a private function a change touches whose body is one call and that has few use sites                                                                                                       |
