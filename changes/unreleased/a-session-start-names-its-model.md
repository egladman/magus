### Changed

- **A session start that names no model is refused.** It ran on the app's default,
  the cheapest model, unseen. The refusal says to pass `model`; a start that forks
  the current session is advised that it runs on this session's model.
