//go:build buzz_safe

package buzz

// jitTagged reports whether an alternate Value representation is selected, which
// deliberately withholds the JIT backends (see the !buzz_safe
// clauses on vm/jit_{amd64,arm64}.go) and the heap attribution that only the
// nanbox representation records.
const jitTagged = true
