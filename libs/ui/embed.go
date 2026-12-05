package ui

import (
	_ "embed"
)

// ModulePath is the import spelling: `import "ui"`.
const ModulePath = "ui"

// Source is the ui module's Buzz half: the node, event and program types and
// every constructor. Module binds it together with its natives.
//
//go:embed ui.buzz
var Source string
