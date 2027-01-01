package search

import (
	"context"
	"slices"

	"github.com/FlavioCFOliveira/GoGraph/graph"
)

// Component is a strongly connected component. Cyclic is true for a
// multi-node component or a singleton with a self-loop.
type Component[N comparable] struct {
	Nodes  []N
	Cyclic bool
}

// TarjanSCCFrom returns components in sink-first order. For an edge across
// components the target component always precedes the source component.
// Discovery follows the reader's node and row order.
// +spec=Every enumerated node belongs to exactly one component, including isolates.
// +link=component://docs/algorithms.md#ordering-a-reader
func TarjanSCCFrom[N comparable, E graph.Edge[N]](ctx context.Context, g graph.ForwardReader[N, E]) ([]Component[N], error) {
	return readerComponents(ctx, g, nil)
}

// TopologicalComponents orders components source-first, keeping cycles intact.
// Supply a total order on distinct keys for reproducible results independent
// of iteration order. With nil compare, ties follow reverse DFS finish order.
// The order is deterministic with a total comparator, but may differ from
// choosing the smallest available source at each step.
func TopologicalComponents[N comparable, E graph.Edge[N]](ctx context.Context, g graph.ForwardReader[N, E], compare func(N, N) int) ([]Component[N], error) {
	components, err := readerComponents(ctx, g, compare)
	if err != nil {
		return nil, err
	}
	slices.Reverse(components)
	return components, nil
}

// TopologicalSortFrom orders all nodes of an acyclic reader using the same
// tie breaking as TopologicalComponents. A cycle, including a self-loop,
// returns nil and ErrCycle. Cancellation discards any partial result.
func TopologicalSortFrom[N comparable, E graph.Edge[N]](ctx context.Context, g graph.ForwardReader[N, E], compare func(N, N) int) ([]N, error) {
	components, err := TopologicalComponents(ctx, g, compare)
	if err != nil {
		return nil, err
	}
	order := make([]N, 0, len(components))
	for _, c := range components {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if c.Cyclic {
			return nil, ErrCycle
		}
		order = append(order, c.Nodes[0])
	}
	return order, nil
}

func readerComponents[N comparable, E graph.Edge[N]](ctx context.Context, g graph.ForwardReader[N, E], compare func(N, N) int) ([]Component[N], error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	roots := g.Nodes()
	if compare != nil {
		var nodes []N
		for n := range roots {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			nodes = append(nodes, n)
		}
		// Visit larger keys first since topological order reverses completion.
		slices.SortFunc(nodes, compare)
		slices.Reverse(nodes)
		roots = slices.Values(nodes)
	}

	type frame struct {
		node N
		low  int
		base int
		loop bool
	}
	// Zero is unseen, positive indices are active, -1 is already assigned.
	index := make(map[N]int)
	var active, pending []N
	var work []frame
	var result []Component[N]

	enter := func(n N) error {
		idx := len(index) + 1
		index[n] = idx
		active = append(active, n)
		f := frame{node: n, low: idx, base: len(pending)}
		// Each frame owns a suffix of pending. Drain the row now so a deep
		// walk never needs a suspended iterator per ancestor.
		for edge := range g.Outgoing(n) {
			if err := ctx.Err(); err != nil {
				return err
			}
			dst := edge.Target()
			if dst == n {
				f.loop = true
			}
			if seen := index[dst]; seen == 0 {
				pending = append(pending, dst)
			} else if seen > 0 {
				f.low = min(f.low, seen)
			}
		}
		row := pending[f.base:]
		if compare == nil {
			slices.Reverse(row)
		} else {
			slices.SortFunc(row, compare)
		}
		work = append(work, f)
		return nil
	}

	for root := range roots {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if index[root] != 0 {
			continue
		}
		if err := enter(root); err != nil {
			return nil, err
		}
		for len(work) > 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			top := &work[len(work)-1]
			if len(pending) > top.base {
				dst := pending[len(pending)-1]
				pending = pending[:len(pending)-1]
				// A prior sibling may already have reached this destination.
				if idx := index[dst]; idx == 0 {
					if err := enter(dst); err != nil {
						return nil, err
					}
				} else if idx > 0 {
					top.low = min(top.low, idx)
				}
				continue
			}

			work = work[:len(work)-1]
			if len(work) > 0 {
				parent := &work[len(work)-1]
				parent.low = min(parent.low, top.low)
			}
			if top.low != index[top.node] {
				continue
			}
			var members []N
			for {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				n := active[len(active)-1]
				active = active[:len(active)-1]
				index[n] = -1
				members = append(members, n)
				if n == top.node {
					break
				}
			}
			if compare != nil {
				slices.SortFunc(members, compare)
			}
			result = append(result, Component[N]{Nodes: members, Cyclic: top.loop || len(members) > 1})
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return result, nil
}
