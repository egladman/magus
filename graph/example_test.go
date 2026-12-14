package graph_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/egladman/magus"
	_ "github.com/egladman/magus/engine/buzz"
	"github.com/egladman/magus/graph"
	"github.com/egladman/magus/libs/safetyscissors/tier"
	"github.com/egladman/magus/types"
)

func ExampleOpen() {
	root, err := os.MkdirTemp("", "graph-example")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(root)
	if err := os.WriteFile(filepath.Join(root, "magusfile.buzz"), nil, 0o600); err != nil {
		panic(err)
	}
	ctx := context.Background()
	ws, err := magus.Open(ctx, root, magus.WithSpawnRule(tier.Ceiling))
	if err != nil {
		panic(err)
	}
	defer ws.Close()
	reader, err := graph.Open(ctx, ws)
	if err != nil {
		panic(err)
	}
	defer reader.Close()
	q := types.KnowledgeQuery{Kinds: []string{types.KindProject}}
	result, err := reader.Query(ctx, q, types.KnowledgeQueryOptions{Limit: 5})
	if err != nil {
		panic(err)
	}
	for _, m := range result.Matches {
		fmt.Println(m.ID)
	}
	// Output: project:.
}
