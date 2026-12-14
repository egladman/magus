package buzz

import (
	"fmt"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

func TestParseDir(t *testing.T) {
	tree := fstest.MapFS{
		"pkg/b.buzz":   {Data: []byte("namespace b; export fun answer() > int { return 42; }")},
		"pkg/a.buzz":   {Data: []byte("namespace a; import \"unavailable\"; unavailable\\run();")},
		"pkg/c.go":     {Data: []byte("!")},
		"pkg/d/f.buzz": {Data: []byte("!")},
	}
	files, err := ParseDir(tree, "pkg", Parse)
	require.NoError(t, err)
	require.Len(t, files, 2)
	require.Equal(t, "pkg/a.buzz", files[0].Path)
	require.Equal(t, "pkg/b.buzz", files[1].Path)
	tree["pkg/c.buzz"] = &fstest.MapFile{Data: []byte("fun invalid(")}
	_, err = ParseDir(tree, "pkg", Parse)
	require.ErrorContains(t, err, "pkg/c.buzz")
}

func BenchmarkParseDir(b *testing.B) {
	tree := fstest.MapFS{}
	for i := range 32 {
		tree[fmt.Sprintf("%d.buzz", i)] = &fstest.MapFile{Data: []byte(fmt.Sprintf("namespace lib%d; export fun value() > int { return %d; }", i, i))}
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := ParseDir(tree, ".", Parse); err != nil {
			b.Fatal(err)
		}
	}
}
