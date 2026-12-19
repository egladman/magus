### Fixed

- **A declared output glob is an accepted write path.** A claim naming a glob a target declares as output, such as `console/gen/assets/*`, was refused as a directory while that tree was empty, so a job regenerating it could not name it. The exact claim now passes whatever the directory holds. A wider glob or a bare directory keeps the refusal.
