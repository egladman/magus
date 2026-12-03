### Changed

- **Breaking for SDK callers: `libs/codec` splits into `libs/codec/json` and
  `libs/codec/json/lines`.** Marshalling (`Marshal`, `Unmarshal`, `UnmarshalStrict`,
  `RawMessage`, the error types and `ObjectSchema`) moves to package `json` under
  `libs/codec/json`, names unchanged. The JSON Lines store moves to package `lines`
  under `libs/codec/json/lines` with new names: `JSONL[T]` is `Store[T]`, `NewJSONL` is
  `NewStore`, `ReadLines`, `AppendLines` and `RewriteLines` are `Read`, `Append` and
  `Rewrite`, `JSONLConfig`, `JSONLOption` and `JSONLConfigError` are `Config`, `Option`
  and `ConfigError`, `Lines`, `Line` and `LineError` are `File`, `Entry` and `EntryError`,
  `ErrLineUndecodable` is `ErrUndecodable`, `UnfinishedLineError` is `UnfinishedError`
  and `ErrUnfinishedLine` is `ErrUnfinished`. The file lock (`WithLock`, `LockWait`,
  `LockHeldError`) stays in `libs/codec`. No alias remains at the old names.
