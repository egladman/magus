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

// PortraitPath is the import spelling: `import "portrait"`. It is the file's
// bare name because the views import it as a sibling.
const PortraitPath = "portrait"

// Portrait is the Buzz source of the portrait module, which draws the picture
// of a person who has none.
//
//go:embed portrait.buzz
var Portrait string

// ScanPath is the import spelling: `import "scan"`, bare as PortraitPath is.
const ScanPath = "scan"

// Scan is the Buzz source of the scan module, which draws the square code a
// phone's camera opens.
//
//go:embed scan.buzz
var Scan string

// DrawPath is the import spelling: `import "draw/gen/draw"`, the file's own
// path beside the views.
const DrawPath = "draw/gen/draw"

// Draw is the Buzz copy of package draw: what is on screen at one moment, as
// plain data.
//
//go:embed draw/gen/draw.buzz
var Draw string

// WebPath is the import spelling: `import "web"`, bare as PortraitPath is.
const WebPath = "web"

// Web is the Buzz source of the web module, which turns what Draw declares
// into a page.
//
//go:embed web.buzz
var Web string

//go:embed views.css
var look string
