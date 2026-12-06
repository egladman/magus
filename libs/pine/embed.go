package pine

import (
	_ "embed"
)

// ModulePath is the import spelling: `import "pine"`.
const ModulePath = "pine"

// Source is the pine module's Buzz half: the node, event and program types and
// every constructor. Module binds it together with its natives.
//
//go:embed pine.buzz
var Source string
