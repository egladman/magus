package spells

import (
	"testing"
	"testing/fstest"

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
	require.Equal(t, registry{"a": {file: "a/custom.buzz", name: "tool"}, "b": {file: "b/custom.buzz", name: "tool"}}, got)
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
