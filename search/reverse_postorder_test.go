package search

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/FlavioCFOliveira/GoGraph/graph"
	"github.com/FlavioCFOliveira/GoGraph/graph/csr"
)

func TestReversePostorder(t *testing.T) {
	t.Parallel()
	// Diamond with a duplicate edge and a disconnected vertex. Vertex 3
	// finishes first even though DFS discovers it before vertex 2.
	c := csr.FromArrays[struct{}](
		[]uint64{0, 3, 4, 5, 5, 5},
		[]graph.NodeID{1, 1, 2, 3, 3}, nil, 5, 5)
	for _, tc := range []struct {
		src  graph.NodeID
		want []graph.NodeID
	}{
		{0, []graph.NodeID{0, 2, 1, 3}},
		{2, []graph.NodeID{2, 3}},
		{4, []graph.NodeID{4}},
		{5, nil},
		{^graph.NodeID(0), nil},
	} {
		if got := ReversePostorder(c, tc.src); !slices.Equal(got, tc.want) {
			t.Errorf("src %d: got %v, want %v", tc.src, got, tc.want)
		}
	}
	if got := ReversePostorder(&csr.CSR[struct{}]{}, 0); got != nil {
		t.Errorf("empty graph: got %v, want nil", got)
	}
}

func TestReversePostorderCycle(t *testing.T) {
	t.Parallel()
	// Follow 2 before 1, skipping the self-loop at 2 and back edge to 0.
	c := csr.FromArrays[struct{}](
		[]uint64{0, 2, 3, 5, 6},
		[]graph.NodeID{2, 1, 3, 2, 3, 0}, nil, 4, 6)
	want := []graph.NodeID{0, 1, 2, 3}
	got, err := ReversePostorderCtx(t.Context(), c, 0)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %v, %v, want %v, nil", got, err, want)
	}
}

func TestReversePostorderDeepChain(t *testing.T) {
	t.Parallel()
	const n = 20000
	offsets := make([]uint64, n+1)
	edges := make([]graph.NodeID, n-1)
	for i := range edges {
		offsets[i+1] = uint64(i + 1)
		edges[i] = graph.NodeID(i + 1)
	}
	offsets[n] = n - 1
	c := csr.FromArrays[struct{}](offsets, edges, nil, n, n-1)
	got := ReversePostorder(c, 0)
	if len(got) != n {
		t.Fatalf("got %d nodes, want %d", len(got), n)
	}
	for i, v := range got {
		if v != graph.NodeID(i) {
			t.Fatalf("order[%d] = %d", i, v)
		}
	}

	// Cancel on entry and again after the traversal has finished some nodes.
	for _, polls := range []int64{0, 6} {
		ctx := &cancelAfterNCalls{Context: t.Context(), n: polls}
		got, err := ReversePostorderCtx(ctx, c, 0)
		if got != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("after %d polls: got %d nodes, %v", polls, len(got), err)
		}
	}
}
