### Fixed

- **A `magus buzz` script frees its values while it runs.** So does a target run
  without the daemon. A script that served or watched for hours kept every value it
  had made until it ended.
- **A collecting gopherbuzz session no longer frees what is still in use.** A thrown
  value, a finished fiber's error, a built-in method saved to a variable and an FFI
  callback now stay alive.
- **A gopherbuzz `Buffer` no longer leaks a slot.**
