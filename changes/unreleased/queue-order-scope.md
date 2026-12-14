### Fixed

- **Checking several projects together keeps each project's task order.** The merge
  queue could refuse an ordered build with MGS4008 when another project also ran
  its lint task. The check now reports the step that actually runs both tasks
  without ordering them.
