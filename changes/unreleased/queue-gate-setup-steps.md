### Changed

- **Breaking: `magus queue validate` runs the argv after `--`.** `magus queue validate
  --stdin -- magus run ci < plan.json` runs that command with no shell in each stacked
  candidate's box, its stdin `/dev/null`. It writes a JSON Lines verdict per candidate,
  to `--verdicts <file>` or stdout, then an end record with the count.
  [Merge queue](https://eli.gladman.cc/magus/concepts/merge-queue/#validate-runs-one-argv).
- **validate exits 0 when every candidate passed, 1 when one failed, and 3 when a gate
  could not judge one.** Exit 126 or 127, a program that would not start, or a death by
  signal never condemns a change. A signal validate receives reaches every gate's
  process group, and validate then dies by it.
- **validate refuses a plan whose provider builds candidates in its own merge queue.**
  Providers report it as `builds_candidates`.
- **Breaking: `magus queue apply` reads only an ended verdict stream.** It refuses a
  source with no verdict at all, a stream without its end record, and one whose count or
  base commit is wrong; a change with no verdict waits, as not passed.
- **`mergequeue\validate(plan, target: "ci")` validates from Buzz.** It returns
  `result\Result::<[CandidateVerdict]>` from the same Go path as the CLI, and an unknown
  target is a diagnostic before any candidate is built.
- **`queue gate --stdin-file`** hands a file, such as a saved shard plan, to the gate
  command's stdin.
- **Breaking: `validate --gate`, `validate --setup` and `gate --setup` are gone.** The
  gate's target installs what it needs. `apply --reproduce-gate` and
  `--reproduce-regenerate` are gone with them, and apply reads a verdict directory of
  `<id>/verdict.json` files and `.done` as holding nothing.
