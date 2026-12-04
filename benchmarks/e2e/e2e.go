package e2e

import (
	// Host bindings register built-in spells process-wide. Keeping these
	// end-to-end tests in a separate package isolates that registration from
	// magus's own spell fixtures.
	_ "github.com/egladman/magus/internal/interp/bindings"
)
