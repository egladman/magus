package buzzgen

func hostedFamily() family {
	packages := map[string]packageGap{}
	for pkg, why := range missingLibrary {
		packages[pkg] = packageGap{lacks: LackLibrary, why: why}
	}
	for pkg, why := range missingLanguage {
		packages[pkg] = packageGap{lacks: LackBuzz, why: why}
	}
	return family{
		name:     "hosted",
		packages: packages,
		// A timestamp and a duration cross as their text, so the unit
		// travels with the value.
		types: TypeTable{
			"time.Time":     {Name: "str", Zero: "\"\""},
			"time.Duration": {Name: "str", Zero: "\"\""},
		},
	}
}

// missingLibrary names the Go packages whose calls need a Buzz library that
// does not exist yet, and what that library would hold.
var missingLibrary = map[string]string{
	"time":          "no time module: no instant, duration arithmetic, zone or formatting",
	"log/slog":      "no structured log",
	"net/http":      "no HTTP server; magus hosts a client module outside gopherbuzz/std",
	"database/sql":  "no SQL driver reachable from Buzz",
	"net/url":       "magus hosts a url module outside gopherbuzz/std",
	"net":           "no sockets or interface addresses",
	"net/netip":     "no address type",
	"encoding/json": "std serialize decodes to Boxed; nothing decodes into a declared object by field tags",
	"encoding/csv":  "no csv writer in gopherbuzz/std",
	"image":         "no image decoding or drawing",
	"image/jpeg":    "no image decoding or drawing",
	"image/draw":    "no image decoding or drawing",
	"crypto/rand":   "no cryptographic random source",
	"regexp":        "no regular expressions in gopherbuzz/std",
}

// missingLanguage names the Go packages whose calls need the Buzz language
// itself to change.
var missingLanguage = map[string]string{
	"runtime":   "no runtime introspection",
	"unsafe":    "no pointer",
	"reflect":   "no reflection over declared types",
	"os/signal": "no signal delivery",
}
