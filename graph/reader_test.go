package graph

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/egladman/magus/libs/testkit"
	"github.com/egladman/magus/types"
)

func TestMain(m *testing.M) { testkit.Main(m) }

type order []int

func (o order) Rank(_ context.Context, q types.KnowledgeQuery, c []Candidate) ([]int, error) {
	q.Kinds[0] = "changed"
	c[0].ID = "changed"
	return o, nil
}

func TestKnowledgeReaderRank(t *testing.T) {
	q := types.KnowledgeQuery{Kinds: []string{"target"}}
	m := []types.KnowledgeMatch{{ID: "a"}, {ID: "b"}}
	for _, bad := range []order{{1}, {1, 1}, {-1, 0}, {2, 1}} {
		require.Error(t, reorder(t.Context(), bad, q, m))
		require.Equal(t, "a", m[0].ID)
	}
	require.NoError(t, reorder(t.Context(), order{1, 0}, q, m))
	require.Equal(t, "b", m[0].ID)
	require.Equal(t, "a", m[1].ID)
	require.Equal(t, "target", q.Kinds[0])
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, reorder(ctx, order{0, 1}, q, m), context.Canceled)
}
