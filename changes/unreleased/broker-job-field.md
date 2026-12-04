### Changed

- **Breaking: the broker's seat and group report name their job under `job`, not `lease`.**
  `broker.Seat.Lease` and `broker.Group.Lease` are now `Job`, and their JSON key changes
  from `lease` to `job`. A reader of the broker's work report that reads `lease` on a seat
  or a group reads nothing; read `job`. The `lease` key on a hold, a piece of work and a
  job stop stays.
