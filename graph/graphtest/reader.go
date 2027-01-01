// Package graphtest provides contract checks for graph readers.
package graphtest

import (
	"iter"
	"maps"
	"testing"

	"github.com/FlavioCFOliveira/GoGraph/graph"
)

// CheckReader checks a fixed reader against a fixture with comparable edge
// values. It compares multiplicities in both directions, independent of order.
// Include every node once, even when no edge touches it.
func CheckReader[N comparable, E interface {
	graph.Edge[N]
	comparable
}](t testing.TB, g graph.Reader[N, E], nodes []N, edges []E) {
	t.Helper()
	want := make(map[N]bool)
	for _, n := range nodes {
		if want[n] {
			t.Fatalf("duplicate fixture node %v", n)
		}
		want[n] = true
	}
	for _, e := range edges {
		if !want[e.Source()] || !want[e.Target()] {
			t.Fatalf("unknown fixture endpoint on %v", e)
		}
	}
	checkStop(g.Nodes())
	seen := make(map[N]bool)
	for n := range g.Nodes() {
		if seen[n] || !want[n] {
			t.Fatalf("duplicate or unexpected node %v", n)
		}
		seen[n] = true
	}
	if !maps.Equal(seen, want) {
		t.Fatalf("nodes %v, want %v", seen, want)
	}
	checkRows(t, nodes, edges, "Outgoing", g.Outgoing, E.Source)
	checkRows(t, nodes, edges, "Incoming", g.Incoming, E.Target)
}

func checkRows[N, E comparable](t testing.TB, nodes []N, edges []E, name string, row func(N) iter.Seq[E], endpoint func(E) N) {
	t.Helper()
	remaining := make(map[E]int)
	for _, e := range edges {
		remaining[e]++
	}
	for _, n := range nodes {
		checkStop(row(n))
		for e := range row(n) {
			if endpoint(e) != n || remaining[e] == 0 {
				t.Fatalf("%s(%v) yielded unexpected edge %v", name, n, e)
			}
			remaining[e]--
		}
	}
	for e, count := range remaining {
		if count != 0 {
			t.Fatalf("%s missing %d copies of %v", name, count, e)
		}
	}
}

// Range detects iterators that keep yielding after the consumer stops.
func checkStop[T any](seq iter.Seq[T]) {
	for range seq {
		break
	}
}
