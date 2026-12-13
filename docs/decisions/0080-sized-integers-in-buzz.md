---
title: "ADR 0080: sized integers in buzz"
order: 80
description: Go's sized integers reach Buzz source through an ints module that exports eight type names by a typed Go call. `x as T` is a checked conversion that throws a catchable error, `T(x)` is Go's wrapping conversion, an int never widens implicitly, and a literal takes its type from context. The bytecode format moves to version 23. This amends the type table of ADR 0035, whose sized-integer row mapped to int or double.
tags: [adr, decision, buzz, gopherbuzz, integers, codegen]
status: accepted
date: 2026-12-09
---

# ADR 0080: sized integers in buzz

## Context

[ADR 0035](0035-buzz-bindings-come-from-one-config-driven-generator.md) set the goal that
every Go type has a Buzz form buzzgen writes mechanically. Its type table mapped "other
sized ints, `uint*`" to `int` or `double`, refusing overflow, and left the row not built.
A Buzz `int` holds 48 bits. A Go `int64`, a `uint64` hash or a `uint32` mask does not fit
one, so a mirrored Go API either refused those values or lost bits.

Steps 1 to 3 gave the VM sized values and raw locals. Step 4 had to name the types in
Buzz source. The design read the code at c6c789bd6 on 2026-12-08 and found:

- `object int64 { n: int = 1 } final v = int64{}; v is int64` printed `false`, where
  upstream prints `true`. `buzzIsType` and `buzzCast` matched the eight names as
  strings before they looked at objects, so step 3 had changed the meaning of an
  upstream-valid program.
- `5 as int64` compiled with no import, because `as` and `is` targets never passed
  `checkTypeNames`.
- The raw path fused only four-instruction windows, so `(h ^ i) * prime` stayed tagged
  and boxed.

The person ruled on eleven decisions on 2026-12-08 (D1 to D11 below).

## Decision

| behavior                                                                                                                                                                                  | enforcement                                                                                                | State   |
| ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------- | ------- |
| `import "ints"` names `int8` to `uint64`, bare or as `ints\int64`. The module exports them with `Session.SetModuleTypes`, a typed Go call (D1, D3, D4).                                   | `libs/gopherbuzz/std/ints.go`, `libs/gopherbuzz/types/types.go`                                            | done    |
| Without the import the names are free, and `is` and `as?` match a declared `object int64`. With it, declaring one of the eight names is a compile error (D2).                             | `libs/gopherbuzz/testdata/object_named_int64.buzz`, `TestADeclaredNameConflictsWithAnExport`               | done    |
| `x as T` keeps the number or throws; a double truncates toward zero first. The throw is an ordinary error a try/catch catches, interpreted and after a JIT deopt alike (D5).              | `libs/gopherbuzz/testdata/sized_int_as_catch.buzz`, `TestAFailedCheckedCastIsCaught`                       | done    |
| `T(x)` is Go's conversion: it wraps an integer to T's width, reinterprets the sign, never throws and takes no double (D5).                                                                | `libs/gopherbuzz/testdata/sized_int_conversion.buzz`                                                       | done    |
| An `int` never widens into a sized type implicitly; the error's fix line names both conversions (D6).                                                                                     | `TestNoImplicitIntWidening`                                                                                | done    |
| A literal takes its type from the expected type, then from a sized operand on either side, else `int`. A constant expression folds in that type, and an overflow is a compile error (D7). | `libs/gopherbuzz/testdata/sized_int_literals.buzz`, `libs/gopherbuzz/testdata/sized_int_wide_literal.buzz` | done    |
| A conversion's argument is typed on its own unless it is a constant, and a for-loop init keeps its annotation.                                                                            | `TestAConversionArgumentIsTypedOnItsOwn`, `TestAForInitKeepsItsAnnotation`                                 | done    |
| The checker marks each sized node and the compiler emits typed opcodes from the marks; a program that imports `ints` must be checked before it compiles (D8).                             | `TestAnUncheckedProgramIsRefused`                                                                          | done    |
| Entry into a sized slot is checked by a cold opcode, so `Exec`'s hot switch is unchanged (D9).                                                                                            | `OpSizedCheck` in `libs/gopherbuzz/vm/op_code.go`                                                          | done    |
| The compiler lowers a nested sized expression to three-address form, so each statement fuses to one raw instruction (D10).                                                                | `libs/gopherbuzz/compiler.go`                                                                              | done    |
| The checked raw store for sized parameters, call results and fields (D10).                                                                                                                | none yet                                                                                                   | planned |
| The sized constant and the AST marks enter the bytecode format at version 23.                                                                                                             | `BytecodeVersion` in `libs/gopherbuzz/vm/marshal.go`                                                       | done    |
| The native bar covers call-free loops under the JIT. The interpreted and with-call cases are measured before anything more is promised (D11).                                             | BenchmarkLoopSumInt64 with the JIT off and with one call                                                   | planned |

### Principles checked

- [The checker catches it](../design/principles/the-checker-catches-it.md): mixing two
  sized types, an implicit widening and an overflowing constant are compile errors, and
  only a value the checker cannot see reaches the runtime check of `as`.
- [No silent defaults](../design/judgment/no-silent-defaults.md): an unchecked program that
  imports `ints` is refused rather than compiled with every sized annotation read as `int`.
- [Delete before you add](../design/principles/delete-before-you-add.md): the by-name arms
  in `buzzIsType` and `buzzCast` were removed, not guarded.
- [Measured, not asserted](../design/principles/measured-not-asserted.md): the native claim
  is limited to the loops the step-4 benchmarks measured.

## Alternatives

### A declaration form in module source

`export extern type int64;` would let the module read as Buzz. It lost because it adds a
grammar production upstream lacks, any program could write it, and the name would still
bind to a VM kind by its spelling. Evidence: the step-4 design, section 1. Reopen if a
second host module needs to export types and a Go call proves awkward for it.

### Only `x as T`, wrapping as Go does

What step 3 built. It lost because a silent wrap on the one conversion a script reaches
for loses data with no signal; Swift traps on `Int8(x)` overflow for the same reason.
Evidence: the D5 ruling of 2026-12-08. Reopen if the checked form costs a measured hot
loop more than its check.

### Implicit widening from `int`

The earlier approved plan widened at assignment, argument and return. It lost because
`final big: int64 = a * b` with `int` operands multiplies in 48 bits, wraps, then widens,
the bug Error Prone's IntLongMath exists to catch. Evidence: the D6 ruling. Reopen if
buzzgen's mirrored APIs show `as int64` friction across many call sites; a narrower
widening can be added later without breaking a program, the reverse cannot.

### Go's untyped constants in full

Arbitrary-precision constants through named constants would match Go exactly. It lost
for scope: the literal rule covers the cases buzzgen emits, and named constants would
need a second constant evaluator. Evidence: the D7 ruling. Reopen when a mirrored Go
package needs a typed named constant.

### More operand codes on `OpCheckType`

It lost because a case added to `Exec` costs the suite 25 to 55 percent, as the README's
performance section records. Evidence: the D9 ruling. Reopen if a cold dispatch shows up
in a profile of a sized loop.

## Consequences

- buzzgen can emit `int64` and the other sized types instead of refusing them, closing
  ADR 0035's sized-integer row once it does.
- An upstream program compiles to the same bytes; only a program that imports `ints`
  sees the new opcodes.
- A bytecode cache written before version 23 is rejected and rebuilt.
- A failed checked conversion is catchable, so a script can test a narrowing without a
  pre-check.

## Open questions

- `import "ints"` is reported unused (BZZ3001) in a script that uses a bare `int64`. The
  parser marks an import used only by its qualifier, and it cannot see a module's
  exported types; the fix lives in `libs/gopherbuzz/session.go`.
- Whether a sized loop that calls a function gets a second dispatch loop or a JIT that
  survives calls waits on the D11 measurement.
