package buzz

import (
	"fmt"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

func TestParseFiles(t *testing.T) {
	tree := fstest.MapFS{
		"pkg/b.buzz": {Data: []byte("namespace b; export fun answer() > int { return 42; }")},
		"pkg/a.buzz": {Data: []byte("namespace a; import \"unavailable\"; unavailable\\run();")},
	}
	files, err := ParseFiles(tree, []string{"pkg/a.buzz", "pkg/b.buzz"}, Parse)
	require.NoError(t, err)
	require.Len(t, files, 2)
	require.Equal(t, "pkg/a.buzz", files[0].Path)
	require.Equal(t, "pkg/b.buzz", files[1].Path)
	tree["pkg/c.buzz"] = &fstest.MapFile{Data: []byte("fun invalid(")}
	_, err = ParseFiles(tree, []string{"pkg/a.buzz", "pkg/c.buzz"}, Parse)
	require.ErrorContains(t, err, "pkg/c.buzz")
}

func BenchmarkParseFiles(b *testing.B) {
	tree := fstest.MapFS{}
	var names []string
	for i := range 32 {
		names = append(names, fmt.Sprintf("%d.buzz", i))
		tree[fmt.Sprintf("%d.buzz", i)] = &fstest.MapFile{Data: []byte(fmt.Sprintf("namespace lib%d; export fun value() > int { return %d; }", i, i))}
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := ParseFiles(tree, names, Parse); err != nil {
			b.Fatal(err)
		}
	}
}
