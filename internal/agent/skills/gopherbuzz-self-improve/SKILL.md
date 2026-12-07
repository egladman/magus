# Making gopherbuzz cheaper, one proven change at a time

{{if .Full}}This is a loop for work inside magus's own repository, on `libs/gopherbuzz`. Each
pass picks one benchmark, traces the lines that cost the most, makes one change to
an opcode or to the machine code the JIT emits, and keeps the change only when a
measurement proves it. Most attempts are reverted. The ledger of attempts is the
product as much as the wins are.{{else}}Loop over `libs/gopherbuzz` in magus's own repository. One pass: one benchmark, one traced line range, one hypothesis, one change, one measurement. Keep only what is proven; record every attempt.{{end}}

## What this loop never does

- It never weakens, skips or deletes a test to make a change pass.
- It never special-cases a benchmark: no check for a benchmark's name, its
  constants or its exact shape. A change must help any program with that pattern.
- It never keeps a win on one architecture that breaks or slows another. The JIT
  architectures are amd64 and arm64, and the interpreter runs everywhere.
- It never keeps a change on a result that is not significant.
- It never stacks two changes into one measurement.
- It never commits, stashes or resets. Version control belongs to whoever
  started the loop.

## One pass

1. Pick one benchmark from `libs/gopherbuzz` and name the Buzz program it runs.
2. Record the baseline, 10 runs:

   ```sh
   {{cmd "run"}} go::go-test libs/gopherbuzz -s -- -run '^$' -bench '^BenchmarkLoopSum$' -count 10 -benchmem .
   ```

   Save the output the run's ref names as `old.txt`.
3. Trace the hot lines of that program:

   ```sh
   buzz --trace 3-6 --trace-output trace.jsonl program.buzz
   BUZZ_JIT=0 buzz --trace 3-6 --trace-output trace-interpreted.jsonl program.buzz
   ```

   {{if .Full}}The first shows the machine code that ran, in each `jit` entry's `code`. The second
   shows the opcodes of the same lines, in `ops`. `libs/gopherbuzz/docs/tracing.md`
   describes every field and what each layer leaves out. Read the header first: it
   says which layers measured and why any did not.{{else}}First: machine code, in `jit[].code`. Second: opcodes, in `ops`. Fields and limits: `libs/gopherbuzz/docs/tracing.md`. Read the header first: it says which layers measured.{{end}}
4. Write one hypothesis, before changing anything. Name the opcode sequence or the
   emitted instructions, what is wasted, and what the trace should show afterward.
   {{if .Full}}"`LoadName` runs 18 times for 6 passes; a slot load would run with no map lookup"
   is a hypothesis. "Make the loop faster" is not.{{end}}
5. Make one change that tests it.
6. Trace again. If the record does not show what the hypothesis predicted, the
   change did not do what was meant: revert it and record that.
7. Measure, 10 runs, the same command, as `new.txt`. Then `benchstat old.txt new.txt`.
8. Run every test, natively, on both JIT architectures and with the JIT off:

   ```sh
   {{cmd "run"}} test libs/gopherbuzz --no-default-charms
   ```

   {{if .Full}}That target runs the default build under the race detector and the `buzz_safe`
   build. Run it on an arm64 machine and on an amd64 machine. A cross build proves
   only that the code compiles.{{else}}Run it on an arm64 machine and an amd64 machine. A cross build proves only that it compiles.{{end}}
9. Decide. Keep the change only when all of these hold:
   - benchstat reports the change as significant, with a p-value, at 10 runs each
     side, and it is faster;
   - no other benchmark in the package is significantly slower;
   - every test passes on arm64 and on amd64;
   - the trace shows the predicted difference.

   Otherwise revert that change alone, by hand, and leave every other file as it was.
   {{if .Full}}A `~` from benchstat is not a win. Neither is a faster median without a p-value.{{end}}
10. Append one line to the ledger, kept or not. Then start the next pass from step 1.

## The ledger

`libs/gopherbuzz/benchmarks/self-improve.jsonl`, one JSON object a line, appended and
never rewritten:

```json
{"attempt":7,"benchmark":"BenchmarkLoopSum","range":"loopsum.buzz:3-6","hypothesis":"...","change":["vm/jit_arm64.go"],"old_ns":1901097,"new_ns":1722400,"delta_pct":-9.4,"p":0.001,"runs":10,"tests":{"arm64":"pass","amd64":"pass","buzz_safe":"pass"},"trace_confirmed":true,"decision":"kept","reason":""}
```

`decision` is `kept` or `reverted`. A reverted line says why in `reason`: not
significant, slower elsewhere, a test failed on an architecture, the trace did not
confirm it, or one architecture could not be tested. Read the ledger before a pass,
so a hypothesis already refuted is not tried again.

## When to stop and ask

- A test fails before any change is made.
- Only one JIT architecture is at hand. Record the attempt as reverted, with that
  reason, and say which machine is missing.
- The measurements do not settle: two baselines of the same code differ
  significantly. The machine is too busy to prove anything.
- A change would alter what a Buzz program computes or prints.
