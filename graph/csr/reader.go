package csr

import (
	"iter"

	"github.com/FlavioCFOliveira/GoGraph/graph"
)

// Nodes enumerates the CSR row domain [0, MaxNodeID), including empty rows.
// A CSR alone cannot distinguish an isolated vertex from padding in a sparse
// mapper. Use the original LPG read view for exact snapshot membership.
func (c *CSR[W]) Nodes() iter.Seq[graph.NodeID] {
	return func(yield func(graph.NodeID) bool) {
		for id := range c.MaxNodeID() {
			if !yield(id) {
				return
			}
		}
	}
}

// Outgoing visits the row in storage order. VerticesSlice()[id] + uint64(arc.Slot)
// locates the edge in the weight or handle column, when present.
func (c *CSR[W]) Outgoing(id graph.NodeID) iter.Seq[graph.Arc] {
	return func(yield func(graph.Arc) bool) {
		if id >= c.MaxNodeID() {
			return
		}
		for i, dst := range c.edges[c.vertices[id]:c.vertices[id+1]] {
			if !yield(graph.Arc{From: id, To: dst, Slot: i}) {
				return
			}
		}
	}
}
