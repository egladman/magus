# clikit

clikit uses one Go command tree to parse arguments and generate help,
man pages, shell completions, and an API lock file.

When adding a flag, declare it on the [command](command/) that accepts it.
Set its type, default, destination, and help text together. The
[generators](generate/) reject defaults that do not match the flag type.

- Use `command.Main` in an executable. Use `Execute` or `Invoke` in tests
  to inspect the result without exiting the process.
- Declare configuration keys and environment variables in
  [configuration](configuration/).
- Change output formats in [output](output/) and exit codes in [exit](exit/).
