### Changed

- **Breaking: a bare `pattern` block in a splice document replaces one match.** A bare ```pattern now refuses when it matches more than once, naming the count. A document that needs every match writes ```pattern all; ```pattern once states the default outright.
