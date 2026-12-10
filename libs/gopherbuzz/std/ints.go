package std

import (
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/types"
)

// bindInts installs `ints`, the module that names Go's sized integer types:
// int8 through uint64. Upstream has no such module, so an upstream program
// never imports it and none of the eight names means anything there.
func bindInts(s *buzz.Session, _ buzz.ModuleEnv) error {
	exports := make(map[string]types.Type, len(types.SizedTypes()))
	for _, t := range types.SizedTypes() {
		exports[t.TypeName()] = t
	}
	s.SetModuleTypes("ints", exports)
	s.SetNativeModule("ints", mod())
	return nil
}
