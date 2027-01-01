package graph

import "iter"

// Filter keeps edges accepted by keep in both directions. Nodes are preserved,
// including those left isolated. The predicate must be stable across reads.
func Filter[N comparable, E Edge[N]](g Reader[N, E], keep func(E) bool) Reader[N, E] {
	return filtered[N, E]{g, keep}
}

type filtered[N comparable, E Edge[N]] struct {
	Reader[N, E]
	keep func(E) bool
}

func (g filtered[N, E]) Outgoing(n N) iter.Seq[E] { return g.selectEdges(g.Reader.Outgoing(n)) }
func (g filtered[N, E]) Incoming(n N) iter.Seq[E] { return g.selectEdges(g.Reader.Incoming(n)) }

func (g filtered[N, E]) selectEdges(edges iter.Seq[E]) iter.Seq[E] {
	return func(yield func(E) bool) {
		for e := range edges {
			if g.keep(e) && !yield(e) {
				return
			}
		}
	}
}

// OrientedEdge preserves the original edge and its payload across a change
// of direction. Reversed describes orientation relative to Original.
type OrientedEdge[N comparable, E Edge[N]] struct {
	Original E
	Reversed bool
}

// Source returns the start node in the view.
func (e OrientedEdge[N, E]) Source() N {
	if e.Reversed {
		return e.Original.Target()
	}
	return e.Original.Source()
}

// Target returns the end node in the view.
func (e OrientedEdge[N, E]) Target() N {
	if e.Reversed {
		return e.Original.Source()
	}
	return e.Original.Target()
}

// Reverse traverses every edge in the opposite direction.
func Reverse[N comparable, E Edge[N]](g Reader[N, E]) Reader[N, OrientedEdge[N, E]] {
	return oriented[N, E]{Reader: g}
}

// Undirect exposes each edge in both directions, original orientations first.
// +spec=Each self-loop occurs once per row. Parallel and reciprocal edges stay distinct.
// +link=component://docs/read-only-graph.md
func Undirect[N comparable, E Edge[N]](g Reader[N, E]) Reader[N, OrientedEdge[N, E]] {
	return oriented[N, E]{Reader: g, both: true}
}

type oriented[N comparable, E Edge[N]] struct {
	Reader[N, E]
	both bool
}

func (g oriented[N, E]) Outgoing(n N) iter.Seq[OrientedEdge[N, E]] {
	return g.row(n, g.Reader.Outgoing, g.Reader.Incoming)
}

func (g oriented[N, E]) Incoming(n N) iter.Seq[OrientedEdge[N, E]] {
	return g.row(n, g.Reader.Incoming, g.Reader.Outgoing)
}

func (g oriented[N, E]) row(n N, direct, opposite func(N) iter.Seq[E]) iter.Seq[OrientedEdge[N, E]] {
	return func(yield func(OrientedEdge[N, E]) bool) {
		if g.both {
			for e := range direct(n) {
				if !yield(OrientedEdge[N, E]{Original: e}) {
					return
				}
			}
		}
		for e := range opposite(n) {
			if g.both && e.Source() == e.Target() {
				continue
			}
			if !yield(OrientedEdge[N, E]{Original: e, Reversed: true}) {
				return
			}
		}
	}
}
