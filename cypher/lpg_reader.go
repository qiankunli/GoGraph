package cypher

import (
	"iter"
	"sort"

	"github.com/qiankunli/GoGraph/cypher/expr"
	"github.com/qiankunli/GoGraph/graph"
	"github.com/qiankunli/GoGraph/graph/lpg"
)

// NewLPGReader exposes a pinned LPG view through the same read-only pipeline
// as application graphs. The caller must keep the view pinned until all reads
// finish. Relationship IDs identify physical slots within this snapshot only.
// +link=component://docs/read-only-graph.md
func NewLPGReader(view *lpg.ReadView[string, float64]) GraphReader {
	r := &lpgReader{lazyNodeResolver: lazyNodeResolver{g: view}, edges: graph.WithIncoming(view), base: make(map[graph.NodeID]uint64)}
	// A handle is optional. Allocate a disjoint ID range per nonempty row
	// so parallel slots remain distinct even when they have no handles.
	var offset uint64
	for id := range view.Nodes() {
		size := len(view.EntryView(id).Neighbours)
		if size == 0 {
			continue
		}
		r.base[id] = offset
		offset += uint64(size)
		r.rows = append(r.rows, lpgRow{source: id, end: offset})
	}
	return r
}

type lpgRow struct {
	source graph.NodeID
	end    uint64
}

type lpgReader struct {
	lazyNodeResolver
	edges graph.Reader[graph.NodeID, graph.Arc]
	base  map[graph.NodeID]uint64
	rows  []lpgRow
}

func (r *lpgReader) Nodes() iter.Seq[uint64] {
	return func(yield func(uint64) bool) {
		for id := range r.edges.Nodes() {
			if !yield(uint64(id)) {
				return
			}
		}
	}
}

func (r *lpgReader) NodeLabels(id uint64) []string { return r.g.NodeLabelsByID(graph.NodeID(id)) }
func (r *lpgReader) NodeProperties(id uint64) expr.MapValue {
	return nodePropsToExprMap(r.g, graph.NodeID(id))
}
func (r *lpgReader) Outgoing(id uint64) iter.Seq[Relationship] {
	return r.relationships(r.edges.Outgoing(graph.NodeID(id)))
}
func (r *lpgReader) Incoming(id uint64) iter.Seq[Relationship] {
	return r.relationships(r.edges.Incoming(graph.NodeID(id)))
}

func (r *lpgReader) relationships(arcs iter.Seq[graph.Arc]) iter.Seq[Relationship] {
	return func(yield func(Relationship) bool) {
		for a := range arcs {
			row := r.g.EntryView(a.From)
			var label string
			if a.Slot < len(row.Handles) && r.g.HasEdgeHandleLabelRecordByID(a.From, a.To, row.Handles[a.Slot]) {
				labels := r.g.EdgeLabelsByHandleID(a.From, a.To, row.Handles[a.Slot])
				if len(labels) > 0 {
					label = labels[0]
				}
			} else {
				var cell uint32
				if a.Slot < len(row.Labels) {
					cell = row.Labels[a.Slot]
				}
				r.g.ForEachSlotRelTypeByID(a.From, a.To, cell, func(name string) {
					if label == "" {
						label = name
					}
				})
			}
			if !yield(Relationship{ID: r.base[a.From] + uint64(a.Slot), StartID: uint64(a.From), EndID: uint64(a.To), Type: label}) {
				return
			}
		}
	}
}

func (r *lpgReader) location(id uint64) (expr.RelSource, bool) {
	i := sort.Search(len(r.rows), func(i int) bool { return id < r.rows[i].end })
	if i == len(r.rows) {
		return expr.RelSource{}, false
	}
	src := r.rows[i].source
	row := r.g.EntryView(src)
	slot := id - r.base[src]
	dst := row.Neighbours[slot]
	if !r.g.Exists(dst) {
		return expr.RelSource{}, false
	}
	m := r.g.AdjList().Mapper()
	start, _ := m.Resolve(src)
	end, _ := m.Resolve(dst)
	var handle uint64
	if slot < uint64(len(row.Handles)) {
		handle = row.Handles[slot]
	}
	return expr.RelSource{StartKey: start, EndKey: end, ByHandle: handle != 0, Handle: handle}, true
}

func (r *lpgReader) RelationshipProperty(id uint64, key string) (expr.Value, bool) {
	src, ok := r.location(id)
	if !ok {
		return nil, false
	}
	return (lazyRelResolver{g: r.g}).RelProperty(src, key)
}

func (r *lpgReader) RelationshipProperties(id uint64) expr.MapValue {
	src, ok := r.location(id)
	if !ok {
		return nil
	}
	return buildEdgeProps(r.g, src.StartKey, src.EndKey, src.Handle, src.ByHandle, nil)
}
