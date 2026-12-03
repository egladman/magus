### Fixed

- **`job fork` refuses a model id the spawn hook would refuse.** An id that is a
  model tier's name, such as `design`, or that no host or model row maps used to
  take the default tier at fork, and the spawn hook then refused the spawn. Fork
  now refuses it, with a fix line naming `model.tier` for a tier's name.
