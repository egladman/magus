package bindings

import (
	"context"
	"fmt"
	"io/fs"

	"github.com/egladman/magus/internal/interp/bindings/ffi"
	buzz "github.com/egladman/magus/libs/gopherbuzz"
	"github.com/egladman/magus/libs/gopherbuzz/vm"
	"github.com/egladman/magus/project"
)

// buildSpell assembles magus\spell: reads of a registered spell's own files, such as a
// default config it ships beside its source. An embedded spell has no path on disk, so
// a script reaches those files only through here.
func buildSpell(obs buzz.DirectObserver) vm.Value {
	s := vm.NewMap()
	s.MapSet("file", directVal(obs, "magus.spell.file", func(_ context.Context, args []vm.Value) (vm.Value, error) {
		body, err := spellFile(ffi.String(args, 0), ffi.String(args, 1))
		if err != nil {
			return vm.Null, ffi.Error(err)
		}
		return ffi.StringVal(string(body)), nil
	}))
	return s
}

// spellFile is the file at name inside the spell registered as id.
func spellFile(id, name string) ([]byte, error) {
	sp, ok := project.DefaultSpellRegistry().Lookup(id)
	if !ok {
		return nil, fmt.Errorf(`magus\spell.file: no spell %q is loaded; import it first`, id)
	}
	if !fs.ValidPath(name) {
		return nil, fmt.Errorf(`magus\spell.file: %q is not a path inside spell %s`, name, id)
	}
	body, err := sp.ReadAsset(name)
	if err != nil {
		return nil, fmt.Errorf(`magus\spell.file: %w`, err)
	}
	return body, nil
}
