package search_test

import (
	"context"
	"errors"
	"iter"
	"slices"
	"testing"

	"github.com/FlavioCFOliveira/GoGraph/graph"
	"github.com/FlavioCFOliveira/GoGraph/graph/csr"
	"github.com/FlavioCFOliveira/GoGraph/search"
)

type readerEdge struct{ from, to string }

func (e readerEdge) Source() string { return e.from }
func (e readerEdge) Target() string { return e.to }

type callReader map[string][]string

func (g callReader) Nodes() iter.Seq[string] { panic("rooted traversal must not enumerate all nodes") }
func (g callReader) Outgoing(src string) iter.Seq[readerEdge] {
	return func(yield func(readerEdge) bool) {
		for _, to := range g[src] {
			if !yield(readerEdge{src, to}) {
				return
			}
		}
	}
}

func TestReaderTraversal(t *testing.T) {
	g := callReader{"root": {"a", "b", "a"}, "a": {"a", "b"}, "b": {"root"}, "other": nil}
	type step struct {
		name  string
		depth int
	}
	var got []step
	visit := func(n string, d int) bool { got = append(got, step{n, d}); return true }
	if err := search.BFSFrom(t.Context(), g, "root", visit); err != nil || !slices.Equal(got, []step{{"root", 0}, {"a", 1}, {"b", 1}}) {
		t.Fatal(got, err)
	}
	got = nil
	if err := search.DFSFrom(t.Context(), g, "root", visit); err != nil || !slices.Equal(got, []step{{"root", 0}, {"a", 1}, {"b", 2}}) {
		t.Fatal(got, err)
	}
	order, err := search.ReversePostorderFrom(t.Context(), g, "root")
	if err != nil || !slices.Equal(order, []string{"root", "a", "b"}) {
		t.Fatal(order, err)
	}
}

func TestReaderParity(t *testing.T) {
	// Parallel edges, a shared successor, a back edge and an isolate.
	c := csr.FromArrays[struct{}]([]uint64{0, 3, 5, 6, 7, 7}, []graph.NodeID{1, 1, 2, 2, 3, 3, 0}, nil, 5, 7)
	type step struct {
		id    graph.NodeID
		depth int
	}
	for root := range c.Nodes() {
		for _, dfs := range []bool{false, true} {
			var got []step
			visit := func(id graph.NodeID, d int) bool { got = append(got, step{id, d}); return true }
			if dfs {
				search.DFS(c, root, visit)
			} else {
				search.BFS(c, root, visit)
			}
			want := got
			got = nil
			var err error
			if dfs {
				err = search.DFSFrom(t.Context(), c, root, visit)
			} else {
				err = search.BFSFrom(t.Context(), c, root, visit)
			}
			if err != nil || !slices.Equal(got, want) {
				t.Fatalf("root %v dfs %v got %v want %v err %v", root, dfs, got, want, err)
			}
		}
		got, err := search.ReversePostorderFrom(t.Context(), c, root)
		if err != nil || !slices.Equal(got, search.ReversePostorder(c, root)) {
			t.Fatal(root, got, err)
		}
	}
}

func TestReaderStop(t *testing.T) {
	g := callReader{"a": {"b"}}
	type walker func(context.Context, graph.ForwardReader[string, readerEdge], string, func(string, int) bool) error
	for _, walk := range []walker{search.BFSFrom[string, readerEdge], search.DFSFrom[string, readerEdge]} {
		visits := 0
		err := walk(t.Context(), g, "a", func(string, int) bool { visits++; return false })
		if visits != 1 || err != nil {
			t.Fatal(visits, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if order, err := search.ReversePostorderFrom(ctx, g, "a"); !errors.Is(err, context.Canceled) || order != nil {
		t.Fatal(order, err)
	}
}
