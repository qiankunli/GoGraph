package graph_test

import (
	"slices"
	"testing"

	"github.com/FlavioCFOliveira/GoGraph/graph"
	"github.com/FlavioCFOliveira/GoGraph/graph/adjlist"
	"github.com/FlavioCFOliveira/GoGraph/graph/csr"
	"github.com/FlavioCFOliveira/GoGraph/graph/graphtest"
	"github.com/FlavioCFOliveira/GoGraph/graph/lpg"
)

func TestReaderCSR(t *testing.T) {
	c := csr.FromArrays[struct{}]([]uint64{0, 2, 3, 3}, []graph.NodeID{1, 1, 1}, nil, 3, 3)
	reader := graph.WithIncoming(c)
	if got := slices.Collect(reader.Nodes()); !slices.Equal(got, []graph.NodeID{0, 1, 2}) {
		t.Fatal(got)
	}
	want := []graph.Arc{{From: 0, To: 1}, {From: 0, To: 1, Slot: 1}, {From: 1, To: 1}}
	graphtest.CheckReader(t, reader, []graph.NodeID{0, 1, 2}, want)
	if got := slices.Collect(reader.Incoming(1)); !slices.Equal(got, want) {
		t.Fatal(got)
	}
	if got := slices.Collect(reader.Outgoing(0)); !slices.Equal(got, want[:2]) {
		t.Fatal(got)
	}
	if got := slices.Collect(reader.Outgoing(^graph.NodeID(0))); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestReaderLPGSnapshot(t *testing.T) {
	g := lpg.New[string, float64](adjlist.Config{})
	defer func() {
		if err := g.Close(); err != nil {
			t.Error(err)
		}
	}()
	for _, name := range []string{"a", "b", "alone"} {
		if err := g.AddNode(name); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if _, err := g.AddEdgeH("a", "b", 0); err != nil {
			t.Fatal(err)
		}
	}
	a, _ := g.AdjList().Mapper().Lookup("a")
	alone, _ := g.AdjList().Mapper().Lookup("alone")
	b, _ := g.AdjList().Mapper().Lookup("b")
	snap := g.BeginRead()
	defer g.EndRead(snap)
	old := graph.WithIncoming(g.ReadAt(snap))
	if err := g.RemoveNode("b"); err != nil {
		t.Fatal(err)
	}
	if err := g.AddNode("late"); err != nil {
		t.Fatal(err)
	}
	if got := slices.Collect(old.Nodes()); len(got) != 3 || !slices.Contains(got, b) {
		t.Fatal(got)
	}
	want := []graph.Arc{{From: a, To: b}, {From: a, To: b, Slot: 1}}
	graphtest.CheckReader(t, old, []graph.NodeID{a, b, alone}, want)
	if got := slices.Collect(old.Incoming(b)); !slices.Equal(got, want) {
		t.Fatal(got)
	}
	current := g.ReadAt(nil)
	if got := slices.Collect(current.Outgoing(a)); len(got) != 0 {
		t.Fatal(got)
	}
	if got := slices.Collect(current.Nodes()); len(got) != 3 || slices.Contains(got, b) {
		t.Fatal(got)
	}
}
