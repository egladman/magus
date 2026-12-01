### Changed

- **`libs/safetyscissors/access` decides who may do what by attribute rules.** A
  `Request[P, T, D]` carries the caller's own principal, target and detail types. A
  `Rule` from `Permit` or `Forbid` names one act, a condition and a one-line
  description, and `Rule.WithHint` gives a forbid's verdict its fix. The package knows no
  role and imports nothing of magus.
- **A `RuleSet` grows add-only.** `New` and `RuleSet.Extend` join a `Scope` of acts and
  rules. A later scope permits only its own acts and may forbid any.
- **`RuleSet.Authorize` never answers yes.** A forbid beats a permit, and an act no permit
  allows is denied with a reason listing each permit. It returns a deny or an error,
  never both.
- **Typed refusals.** `*UndeclaredActError`, `*RedeclaredActError`,
  `*DuplicateRuleError`, `*DuplicateScopeError`, `*ForeignPermitError`,
  `*DeclarationError` and `*ConditionError`.
- **`job.Authorizer` decides advancing a row's authority.** The `job` package declares
  `Authorizer` with `Authorize`, satisfied by `*access.RuleSet` and given by
  `job.WithAuthorizer`; a store with none refuses every `AsAdvance` write. The store is
  the host for the advance, so a defer, the zero `Verdict{}` included, or an advise grants
  it; an ask or a deny refuses it, and a decision the verdict package does not declare is
  refused naming it. magus's CLI
  store permits the unbound root and the integrator whose live row lists the target in
  `Integrates`.
- **`verdict.Verdict.Hint` is a refusal's fix in one sentence.** `verdict.Stricter`
  merges hints on a tie as it merges reasons. The Buzz `GuardVerdict` gains `hint`.
- **Breaking: `job.RefusedError` carries a `verdict.Verdict`.** Its `Rule` and `Remedy`
  fields are gone; read `Verdict.Reason` and `Verdict.Hint`. `job.NewRefusedError`
  builds one with a deny verdict. The message a person sees is unchanged.
- **Breaking: `job.AuthorizeRow` refuses an `AsAdvance` write.** The library no longer
  decides who advances a row: the store's `Authorizer` does. magus no longer lets an
  integrator advance its own row unless its `Integrates` lists it.
