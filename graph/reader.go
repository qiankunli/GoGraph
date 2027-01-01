package graph

import (
	"iter"
	"sync"
)

// Edge exposes the stored orientation of an edge. Implementations can carry
// their own identities, weights and properties without converting to Arc.
type Edge[N comparable] interface {
	Source() N
	Target() N
}

// ForwardReader is the topology needed for forward traversal. Nodes includes
// isolates. Unknown sources yield no edges. Each parallel edge is yielded once.
// Keep the topology fixed throughout traversal, including nested iteration.
type ForwardReader[N comparable, E Edge[N]] interface {
	Nodes() iter.Seq[N]
	Outgoing(N) iter.Seq[E]
}

// Reader adds reverse traversal without changing the orientation or identity
// of the edges returned by ForwardReader.
type Reader[N comparable, E Edge[N]] interface {
	ForwardReader[N, E]
	Incoming(N) iter.Seq[E]
}

// Arc identifies one slot in a source's outgoing row, including parallel
// edges. Slot is zero-based and meaningful only within this snapshot.
type Arc struct {
	From, To NodeID
	Slot     int
}

// Source returns the stored start node.
func (a Arc) Source() NodeID { return a.From }

// Target returns the stored end node.
func (a Arc) Target() NodeID { return a.To }

type indexedReader[N comparable, E Edge[N]] struct {
	ForwardReader[N, E]
	reverse func() map[N][]E
}

// WithIncoming adds a reverse index to a fixed forward view. The first
// incoming traversal takes O(V+E) time and retains O(E) edge values until
// the reader is dropped. Concurrent reads require a concurrency-safe source.
// +spec=Incoming returns the same edge values as Outgoing, including self-loops and parallel edges.
// +link=component://docs/read-only-graph.md
func WithIncoming[N comparable, E Edge[N]](g ForwardReader[N, E]) Reader[N, E] {
	return &indexedReader[N, E]{g, sync.OnceValue(func() map[N][]E {
		in := make(map[N][]E)
		for n := range g.Nodes() {
			for edge := range g.Outgoing(n) {
				dst := edge.Target()
				in[dst] = append(in[dst], edge)
			}
		}
		return in
	})}
}

func (r *indexedReader[N, E]) Incoming(id N) iter.Seq[E] {
	return func(yield func(E) bool) {
		for _, edge := range r.reverse()[id] {
			if !yield(edge) {
				return
			}
		}
	}
}
