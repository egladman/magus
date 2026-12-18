package spell

import (
	"testing"

	"github.com/egladman/magus/libs/spell/gen/catalog"
	"github.com/stretchr/testify/require"
)

func TestWithIsolatesCommandEdits(t *testing.T) {
	base := New(catalog.Go, Options{
		Sources: []string{"*.go"},
		Operations: map[string]Op{"test": {Command: Command{
			Bin: "go", Args: []string{"test"},
			Charms: map[string]Charm{"debug": {Ops: []PatchOp{{Op: "add", Path: "/-", Value: "-v"}}}},
		}}},
	})
	var saved *Options
	derived := base.With(func(o *Options) {
		saved = o
		o.Sources[0] = "*_test.go"
		o.Operations["test"].Args[0] = "list"
		o.Operations["test"].Charms["debug"].Ops[0].Value = "-json"
	})
	saved.Operations["test"].Args[0] = "changed"
	require.Equal(t, []string{"*.go"}, base.Sources())
	require.Equal(t, []string{"*_test.go"}, derived.Sources())
	for s, want := range map[*Spell][]string{base: {"test", "-v"}, derived: {"list", "-json"}} {
		command, ok := s.Command("test")
		require.True(t, ok)
		args, err := command.PreviewArgs([]string{"debug"})
		require.NoError(t, err)
		require.Equal(t, want, args)
	}
}
