package search_test

import (
	"cmp"
	"context"
	"errors"
	"iter"
	"reflect"
	"slices"
	"testing"

	"github.com/FlavioCFOliveira/GoGraph/graph"
	"github.com/FlavioCFOliveira/GoGraph/graph/csr"
	"github.com/FlavioCFOliveira/GoGraph/search"
)

type componentReader struct {
	nodes []string
	rows  map[string][]string
}

func (g componentReader) Nodes() iter.Seq[string] { return slices.Values(g.nodes) }
func (g componentReader) Outgoing(n string) iter.Seq[readerEdge] {
	return func(yield func(readerEdge) bool) {
		for _, dst := range g.rows[n] {
			if !yield(readerEdge{n, dst}) {
				return
			}
		}
	}
}

// +case=Cycles stay in dependency order and only a singleton with a self-loop is cyclic.
func TestReaderComponents(t *testing.T) {
	g := componentReader{[]string{"end", "loop", "b", "a", "start"}, map[string][]string{
		"start": {"a", "b", "a"}, "a": {"b"}, "b": {"a", "loop"}, "loop": {"loop", "end"},
	}}
	want := []search.Component[string]{
		{Nodes: []string{"start"}}, {Nodes: []string{"a", "b"}, Cyclic: true},
		{Nodes: []string{"loop"}, Cyclic: true}, {Nodes: []string{"end"}},
	}
	got, err := search.TopologicalComponents(t.Context(), g, cmp.Compare[string])
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal(got, err)
	}
	g.rows = map[string][]string{"start": {"b", "a", "a"}, "a": {"end"}, "b": {"end"}}
	order, err := search.TopologicalSortFrom(t.Context(), g, cmp.Compare[string])
	if err != nil || !slices.Equal(order, []string{"loop", "start", "a", "b", "end"}) {
		t.Fatal(order, err)
	}
}

// +case=All three-node directed graphs agree with mutual reachability, even when iteration order changes.
func TestReaderComponentsExhaustive(t *testing.T) {
	keys := []string{"a", "b", "c"}
	for mask := range 1 << 9 {
		g := componentReader{slices.Clone(keys), make(map[string][]string)}
		var reach [3][3]bool
		for i, src := range keys {
			for j, dst := range keys {
				if mask&(1<<(3*i+j)) != 0 {
					reach[i][j] = true
					g.rows[src] = append(g.rows[src], dst)
				}
			}
		}
		for k := range keys {
			for i := range keys {
				for j := range keys {
					reach[i][j] = reach[i][j] || reach[i][k] && reach[k][j]
				}
			}
		}
		raw, err := search.TarjanSCCFrom(t.Context(), g)
		if err != nil {
			t.Fatal(err)
		}
		slices.Reverse(raw)
		sorted, err := search.TopologicalComponents(t.Context(), g, cmp.Compare[string])
		if err != nil {
			t.Fatal(err)
		}
		slices.Reverse(g.nodes)
		for _, row := range g.rows {
			slices.Reverse(row)
		}
		again, err := search.TopologicalComponents(t.Context(), g, cmp.Compare[string])
		if err != nil || !reflect.DeepEqual(sorted, again) {
			t.Fatalf("mask %d: %v vs %v, %v", mask, sorted, again, err)
		}
		for _, groups := range [][]search.Component[string]{raw, sorted} {
			pos := map[string]int{}
			for i, c := range groups {
				for _, n := range c.Nodes {
					if _, exists := pos[n]; exists {
						t.Fatalf("mask %d duplicate %s", mask, n)
					}
					pos[n] = i
				}
			}
			for i, a := range keys {
				p, ok := pos[a]
				if !ok || groups[p].Cyclic != reach[i][i] {
					t.Fatalf("mask %d, %s: %v", mask, a, groups)
				}
				for j, b := range keys {
					same := i == j || reach[i][j] && reach[j][i]
					if (p == pos[b]) != same || reach[i][j] && p > pos[b] {
						t.Fatalf("mask %d, %s -> %s: %v", mask, a, b, groups)
					}
				}
			}
		}
		order, err := search.TopologicalSortFrom(t.Context(), g, cmp.Compare[string])
		if reach[0][0] || reach[1][1] || reach[2][2] {
			if order != nil || !errors.Is(err, search.ErrCycle) {
				t.Fatal(mask, order, err)
			}
		} else if err != nil || len(order) != 3 || order[0] != sorted[0].Nodes[0] || order[1] != sorted[1].Nodes[0] || order[2] != sorted[2].Nodes[0] {
			t.Fatal(mask, order, err)
		}
	}
}

type cancelReader struct {
	componentReader
	cancel context.CancelFunc
}

func (g cancelReader) Outgoing(n string) iter.Seq[readerEdge] {
	return func(yield func(readerEdge) bool) {
		if n == "loop" {
			g.cancel()
			yield(readerEdge{n, n})
		}
	}
}

func TestReaderComponentsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	g := cancelReader{componentReader{nodes: []string{"alone", "loop"}}, cancel}
	if got, err := search.TarjanSCCFrom(ctx, g); got != nil || !errors.Is(err, context.Canceled) {
		t.Fatal(got, err)
	}
	if got, err := search.TopologicalSortFrom(ctx, g, cmp.Compare[string]); got != nil || !errors.Is(err, context.Canceled) {
		t.Fatal(got, err)
	}
}

func TestReaderComponentsDeepChain(t *testing.T) {
	const size = 50000
	rows := make([]uint64, size+1)
	edges := make([]graph.NodeID, size-1)
	for i := range edges {
		rows[i+1] = rows[i] + 1
		edges[i] = graph.NodeID(rows[i+1])
	}
	rows[size] = rows[size-1]
	g := csr.FromArrays[struct{}](rows, edges, nil, size, size-1)
	got, err := search.TarjanSCCFrom(t.Context(), g)
	if err != nil || len(got) != size || got[0].Nodes[0] != size-1 || got[size-1].Nodes[0] != 0 {
		t.Fatal(len(got), err)
	}
}
