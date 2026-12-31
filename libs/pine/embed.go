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

// ViewsPath is the import spelling: `import "pine/views"`.
const ViewsPath = "pine/views"

// Views is the Buzz source of the views module: a list with its detail, the
// sheet over it, and the rules they enforce.
//
//go:embed views.buzz
var Views string

//go:embed views.css
var look string
