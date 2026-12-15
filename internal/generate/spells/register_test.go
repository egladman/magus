package spells

import (
	"testing"
	"testing/fstest"

	"github.com/egladman/magus/libs/spell"
	"github.com/egladman/magus/spells"
	"github.com/stretchr/testify/require"
)

func TestDiscover(t *testing.T) {
	entry := []byte("namespace tool; export fun mgs_getName() > str { return \"tool\"; }")
	root := fstest.MapFS{
		"a/custom.buzz": {Data: entry},
		"a/helper.buzz": {Data: []byte("namespace tool; export fun helper() > int { return 1; }")},
		"b/custom.buzz": {Data: entry},
	}
	got, err := discover(root)
	require.NoError(t, err)
	require.Equal(t, spell.Registry{
		"a": {File: "a/custom.buzz", Name: "tool", Namespace: "tool"},
		"b": {File: "b/custom.buzz", Name: "tool", Namespace: "tool"},
	}, got)
	root["a/helper.buzz"].Data = entry
	_, err = discover(root)
	require.ErrorContains(t, err, "a/custom.buzz and a/helper.buzz")
}

func BenchmarkSpellDiscovery(b *testing.B) {
	root := spells.Shipped()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := discover(root); err != nil {
			b.Fatal(err)
		}
	}
}
