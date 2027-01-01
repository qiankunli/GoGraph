package lpg

import (
	"iter"

	"github.com/FlavioCFOliveira/GoGraph/graph"
)

// Nodes enumerates visible nodes, including isolates. Keep the snapshot
// pinned for the entire traversal and the lifetime of any reverse index.
// A view without a snapshot requires a quiescent graph.
func (v *ReadView[N, W]) Nodes() iter.Seq[graph.NodeID] {
	return func(yield func(graph.NodeID) bool) {
		// Release the mapper shard lock before callbacks can re-enter the mapper.
		var cur graph.MapperCursor
		var buf [256]graph.NodeID
		m := v.AdjList().Mapper()
		for !cur.Done() {
			ids, next := m.AppendIDs(buf[:0], cur, len(buf))
			for _, id := range ids {
				if v.Exists(id) && !yield(id) {
					return
				}
			}
			cur = next
		}
	}
}

// Outgoing visits visible slots at the same instant as Nodes. Removing a
// node can leave its physical adjacency in place, so filter both endpoints.
func (v *ReadView[N, W]) Outgoing(id graph.NodeID) iter.Seq[graph.Arc] {
	return func(yield func(graph.Arc) bool) {
		if _, ok := v.AdjList().Mapper().Resolve(id); !ok || !v.Exists(id) {
			return
		}
		for i, dst := range v.EntryView(id).Neighbours {
			if v.Exists(dst) && !yield(graph.Arc{From: id, To: dst, Slot: i}) {
				return
			}
		}
	}
}
