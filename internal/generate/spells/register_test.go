package spells

import (
	"testing"
	"testing/fstest"

	"github.com/egladman/magus/libs/spell"
	"github.com/stretchr/testify/require"
)

func TestDiscover(t *testing.T) {
	entry := []byte("namespace tool; export fun mgs_getName() > str { return \"tool\"; }")
	root := fstest.MapFS{
		"a/custom.buzz":          {Data: entry},
		"a/helper.buzz":          {Data: []byte("namespace tool; export fun helper() > int { return 1; }")},
		"b/custom.buzz":          {Data: entry},
		"a/testdata/custom.buzz": {Data: entry},
		"b/x/custom.buzz":        {Data: entry},
		"b/internal/custom.buzz": {Data: entry},
		"b/examples/custom.buzz": {Data: entry},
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

func TestDiscoverReadsNestedGen(t *testing.T) {
	root := fstest.MapFS{
		"json/gen/json.buzz": {Data: []byte("namespace json; export fun mgs_getName() > str { return \"json\"; }")},
	}
	got, err := discover(root)
	require.NoError(t, err)
	require.Equal(t, spell.Registry{
		"json": {File: "json/gen/json.buzz", Name: "json", Namespace: "json"},
	}, got)
}

func BenchmarkSpellDiscovery(b *testing.B) {
	root := spell.Shipped()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := discover(root); err != nil {
			b.Fatal(err)
		}
	}
}
