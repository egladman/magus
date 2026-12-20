### Changed

Buzz generation requires an explicit module for child packages. Set config.module on the package or override it on each type. An empty module bundles the type where it is reached. Missing child modules now report the configuration key to set. The top-level module no longer supplies a derived child namespace.
