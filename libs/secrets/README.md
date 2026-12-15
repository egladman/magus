# secrets

A [resolver](resolver.go) looks up credentials by reference and remembers
the returned bytes so the caller can mask them in logs.

Create a separate resolver for each workspace. It keeps plaintext in memory
for its lifetime, so a process-wide resolver would retain credentials across
unrelated requests.

The caller supplies the provider and logger. [Resolver tests](resolver_test.go)
cover masking and the cases where a value is too short to mask.
