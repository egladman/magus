# secrets

A caller supplies a provider that reads credentials by opaque reference.
The environment provider reads from the environment. A resolver tracks the exact
bytes it returns for masking in caller-owned output. Classification happens at
resolution, based on where the value came from. The package can also forward a
credential to a child process without giving it the value.

Keep the resolver on the caller's context and choose its lifetime deliberately.
A server that keeps one resolver per workspace retains resolved plaintext for
that workspace's lifetime. Use a separate resolver for each workspace. The
package has no process-wide state and writes nothing on its own. The caller
configures the logger, provider opener, and notice for values too short to mask.
