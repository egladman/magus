package result

import (
	_ "embed"

	buzz "github.com/egladman/magus/libs/gopherbuzz"
)

// ModulePath is the import spelling. It stays outside magus/: importing
// there forces the full workspace load, and a hook may not.
const ModulePath = "result"

// Source is the result module: Diagnostic, Result, ok, fail and caught. It
// imports nothing, so any session can offer it.
//
//go:embed result.buzz
var Source string

// PreludeSource makes Result and Diagnostic nameable bare in a session that
// offers the module. The alias keeps ok, fail and caught under result\: a
// plain import of a declared module binds every export bare.
const PreludeSource = "import Result, Diagnostic from \"result\";\nimport \"result\" as result;\n"

// Prelude is PreludeSource parsed, for buzz.WithPrelude.
func Prelude() (buzz.Prelude, error) {
	return buzz.ParsePrelude(PreludeSource)
}
