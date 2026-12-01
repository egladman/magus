### Fixed

- **A split file is judged by its own lines, not its root's.** Shrinking a root no
  longer fails the files split from it. A split file fails only when its own lines
  drop while it and its root sit under the 1500 floor, and the finding names its
  before and after. `ConformanceItem` gains `own`.
