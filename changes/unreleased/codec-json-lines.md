### Changed

- **Breaking for SDK callers: `libs/codec` splits into `libs/codec/json` and
  `libs/codec/json/lines`.** Marshaling (`Marshal`, `Unmarshal`, `RawMessage`, the error
  types, `ObjectSchema`) moves to package `json`, names unchanged. The JSON Lines store
  moves to package `lines`, and `lines.Locked` takes a store's lock. The file lock stays
  in `libs/codec`. No alias remains at the old names.
- **Breaking for SDK callers: the `lines` names drop their prefixes.** `JSONL[T]`,
  `NewJSONL`, `ReadLines`, `AppendLines` and `RewriteLines` are `Store[T]`, `NewStore`,
  `Read`, `Append` and `Rewrite`. `JSONLConfig`, `JSONLOption`, `JSONLConfigError`,
  `Lines`, `Line` and `LineError` are `Config`, `Option`, `ConfigError`, `File`, `Entry`
  and `EntryError`. `ErrLineUndecodable`, `UnfinishedLineError` and `ErrUnfinishedLine`
  are `ErrUndecodable`, `UnfinishedError` and `ErrUnfinished`.
