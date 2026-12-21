---
title: Job checks
description: Check a proposed formula with a Buzz script, file the evidence, and see how targets select tests.
tags: [jobs, checks, Buzz, tests, spells, test selection]
---

# Job checks

A [job](../jobs.md) can ask for a passing target or a passing Buzz script.
Use a script when no target checks the fact you need. The person who sets the
question supplies the checker. The person solving it supplies the answer.

## Prove a formula with a script check

What is the sum of the first `n` positive odd numbers? The first three add up
to `1 + 3 + 5 = 9`. A few examples suggest `n²`. How can you check the formula
for every `n`, including zero?

Start in a clean Git workspace set up for magus, with `claim.yaml` unused.
Review [the Buzz checker](https://github.com/egladman/magus/blob/main/hack/dev/example-odd-sum.buzz)
and commit it at `hack/dev/example-odd-sum.buzz` before declaring the job.
The job may write only the claim. Its deny list explicitly protects the checker.

```sh
magus job fork --stdin <<'EOF'
{
  "api_version": "safetyscissors.job/v1alpha1",
  "id": "odd-sum",
  "agent": {
    "instructions": "Find a quadratic for the sum of the first n odd numbers. Write [a, b, c] for a*n^2 + b*n + c in claim.yaml. Separate decimal integers with a comma and a space. Each must be between -9999 and 9999. Use at most 24 bytes.",
    "worker": {"type": "new", "reason": "Solve independently without seeing the worked answer."}
  },
  "paths": {
    "write": ["claim.yaml"],
    "deny": ["hack/dev/example-odd-sum.buzz"]
  },
  "check": {"script": "hack/dev/example-odd-sum.buzz", "args": ["claim.yaml"]}
}
EOF
magus job exec odd-sum
```

The checker reads `[a, b, c]` as the coefficients of `P(n) = a*n² + b*n + c`.
Use a comma and a space between decimal integers from −9999 to 9999.
The file may contain at most 24 bytes. The checker never evaluates an
expression from the file.

### Try a formula that almost works

Start with `n² + n`. Run the declared script with the claim as its argument.

```sh
printf '%s\n' '[1, 1, 0]' > claim.yaml
magus buzz --record hack/dev/example-odd-sum.buzz -- claim.yaml
```

The empty sum is zero and `P(0) = 0`, so the base case passes. Now add the
next odd number, `2*n + 1`. The formula adds one too many. The checker reports
the failed induction step.

```text
step failed: P(n+1) - P(n) = 2*n + 2, expected 2*n + 1
```

For any quadratic, subtracting `P(n)` from `P(n+1)` gives
`2*a*n + (a+b)`. The checker compares the two coefficients. We need `2*a = 2`
and `a+b = 1`, so keep `a = 1` and change `b` to zero.

```sh
printf '%s\n' '[1, 0, 0]' > claim.yaml
magus describe file claim.yaml
git add -- claim.yaml
git commit -m 'give the formula for the sum of the first n odd numbers'
magus buzz --record hack/dev/example-odd-sum.buzz -- claim.yaml
```

Now `n²` starts at zero and grows by exactly the next odd number at every
step. By induction it equals the sum for every nonnegative integer. Only the
coefficients are bounded. The proof never needs to pick a largest `n`.

### File the passing result once

Both runs belong to one job attempt. Two runs can print the same output ref.
Check that the last run passed and use its ref in place of `<ref>` below.
If you edit the claim again, rerun the checker before filing.

```sh
magus job exit odd-sum --stdin <<'EOF'
{
  "api_version": "safetyscissors.job-result/v1alpha2",
  "job": "odd-sum",
  "changed_paths": ["claim.yaml"],
  "validation": {
    "command": "magus buzz --record hack/dev/example-odd-sum.buzz -- claim.yaml",
    "output_ref": "<ref>"
  },
  "unresolved": {"risks": []},
  "follow_ups": []
}
EOF
magus job reap odd-sum
```

`job exit` records which run the ref resolved to. `job reap` verifies the
filed evidence and the changes. You can inspect the captured output with
`magus query output <ref>` in the checkout that ran the check. The proof
depends on the checker implementing the right identity. Review it before
trusting the result.

### If you have to hand back a failed check

Commit the claim you tested before filing. Use the failed run's ref in
`validation.output_ref`, describe the wrong step in `unresolved.risks`, and put
a concrete action with that same ref in `follow_ups`. For example,
`"For <ref>, change b to 0 in claim.yaml and rerun the induction check."`

When `job reap` [rejects the result](../jobs.md#following-a-rejected-result),
magus may return the job to the same holder. A rejected submission can belong
to the same job attempt, even though each checker run has a separate run ID.
A running job alone gives no permission to spend more time or money on it.

## Test selection in job checks

A target check names a target and a project. The target's name does not identify its
language: a JavaScript project's `test` does not acquire Go's `-run` or `-skip`
semantics because a Go project uses the same name.

The Go spell sets `testSelection = "go"` on the command its `go-test` op returns.
The field names the selector dialect that the check forwards. An empty field names
none; magus refuses to load a spell that sets an unsupported nonempty dialect.

Magus reads that field through the spells bound to the requested project. It
recognizes a raw op, an explicit op such as `go::go-test`, and a target whose body
only calls spell ops with its own context. For example, a target named
`check_cases` that calls `go["go-test"](ctx)` inherits the same selector dialect.
Charm suffixes do not change the field. Script checks keep their own argv.

For Go checks that resolve this way, job validation reads the tests in the packages
of the write paths and reports tests that `-run` or `-skip` exclude. A check scoped
to exactly those packages may narrow its tests and leave the full run to
integration. Verification can accept a recorded run whose Go selection patterns
differ when all other arguments match; its result names the scope it used.

A complex target may call a Go op while it replaces the arguments or forwards none
of them. A `ctx.needs` dependency also clears forwarded arguments. Magus therefore
does not infer a selector from an op that merely appears in such a body. It reports
the test-selection check as unchecked, and selector-specific evidence must match the
check's arguments when the run records them. Run records from before argument
metadata existed keep their existing treatment. This includes this repository's
complex root `test` target, even though its source explicitly forwards Go selectors.

Use a qualified spell op, or a target that only forwards its own context, when you
need selector-aware validation and evidence. When workspace metadata is missing,
magus leaves selection unchecked and does not relax argument matching.
