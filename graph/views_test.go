package graph_test

import (
	"slices"
	"testing"

	"github.com/FlavioCFOliveira/GoGraph/graph"
	"github.com/FlavioCFOliveira/GoGraph/graph/csr"
	"github.com/FlavioCFOliveira/GoGraph/graph/graphtest"
)

// +case=Parallel and reciprocal edges retain their original slots across direction changes.
func TestReaderViews(t *testing.T) {
	type edge = graph.OrientedEdge[graph.NodeID, graph.Arc]
	c := csr.FromArrays[struct{}]([]uint64{0, 2, 4, 4}, []graph.NodeID{1, 1, 0, 1}, nil, 3, 4)
	g := graph.WithIncoming(c)
	nodes := []graph.NodeID{0, 1, 2}
	a := graph.Arc{From: 0, To: 1}
	b := graph.Arc{From: 0, To: 1, Slot: 1}
	back := graph.Arc{From: 1, To: 0}
	loop := graph.Arc{From: 1, To: 1, Slot: 1}
	graphtest.CheckReader(t, graph.Filter(g, func(e graph.Arc) bool { return e.Source() == e.Target() }), nodes, []graph.Arc{loop})
	rev := graph.Reverse(g)
	graphtest.CheckReader(t, rev, nodes, []edge{
		{Original: a, Reversed: true}, {Original: b, Reversed: true},
		{Original: back, Reversed: true}, {Original: loop, Reversed: true},
	})
	if e := slices.Collect(rev.Outgoing(0)); len(e) != 1 || e[0].Source() != 0 || e[0].Target() != 1 || e[0].Original != back {
		t.Fatal(e)
	}
	u := graph.Undirect(g)
	graphtest.CheckReader(t, u, nodes, []edge{
		{Original: a}, {Original: b}, {Original: back}, {Original: loop},
		{Original: a, Reversed: true}, {Original: b, Reversed: true}, {Original: back, Reversed: true},
	})
	if got := slices.Collect(u.Outgoing(0)); !slices.Equal(got, []edge{{Original: a}, {Original: b}, {Original: back, Reversed: true}}) {
		t.Fatal(got)
	}
	graphtest.CheckReader(t, graph.Filter(rev, func(e edge) bool { return e.Source() == 0 }), nodes, []edge{{Original: back, Reversed: true}})
}

func TestReaderViewEarlyStop(t *testing.T) {
	c := csr.FromArrays[struct{}]([]uint64{0, 2, 2}, []graph.NodeID{1, 1}, nil, 2, 2)
	reads := 0
	g := graph.Filter(graph.WithIncoming(c), func(graph.Arc) bool { reads++; return true })
	for range graph.Undirect(g).Outgoing(0) {
		break
	}
	if reads != 1 {
		t.Fatalf("predicate visited %d edges", reads)
	}
}
