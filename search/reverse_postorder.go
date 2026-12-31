package search

import (
	"context"
	"slices"

	"github.com/FlavioCFOliveira/GoGraph/graph"
	"github.com/FlavioCFOliveira/GoGraph/graph/csr"
	"github.com/FlavioCFOliveira/GoGraph/internal/metrics"
)

// ReversePostorder returns the vertices reachable from src in decreasing
// DFS finish time. Successors are visited in CSR order. The result starts
// with src and is a topological order if the reachable subgraph is acyclic.
// An isolated src yields just src. An out-of-range src yields nil.
func ReversePostorder[W any](c *csr.CSR[W], src graph.NodeID) []graph.NodeID {
	defer metrics.Time("search.ReversePostorder").Stop()
	order, _ := ReversePostorderCtx(context.Background(), c, src)
	return order
}

// ReversePostorderCtx is the cancellable variant of [ReversePostorder].
// It returns nil and ctx.Err() on cancellation, discarding partial results.
func ReversePostorderCtx[W any](ctx context.Context, c *csr.CSR[W], src graph.NodeID) ([]graph.NodeID, error) {
	defer metrics.Time("search.ReversePostorderCtx").Stop()
	if err := ctx.Err(); err != nil {
		metrics.IncCounter("search.ReversePostorderCtx.errors", 1)
		return nil, err
	}
	maxID := c.MaxNodeID()
	if src >= maxID {
		return nil, nil
	}

	// Resume each parent at its next edge after the child finishes.
	type frame struct {
		node graph.NodeID
		next uint64
	}
	offsets, edges := c.VerticesSlice(), c.EdgesSlice()
	visited := make([]uint64, bitsetWordsFor(maxID))
	setVisited(visited, src)
	stack := make([]frame, 1, 32)
	stack[0] = frame{src, offsets[src]}
	order := make([]graph.NodeID, 0, min(maxID, 64))
	for steps := 1; len(stack) > 0; steps++ {
		if steps&0xfff == 0 {
			if err := ctx.Err(); err != nil {
				metrics.IncCounter("search.ReversePostorderCtx.errors", 1)
				return nil, err
			}
		}
		top := &stack[len(stack)-1]
		if top.next == offsets[top.node+1] {
			order = append(order, top.node)
			stack = stack[:len(stack)-1]
			continue
		}
		child := edges[top.next]
		top.next++
		if !isVisited(visited, child) {
			setVisited(visited, child)
			stack = append(stack, frame{child, offsets[child]})
		}
	}
	slices.Reverse(order)
	if err := ctx.Err(); err != nil {
		metrics.IncCounter("search.ReversePostorderCtx.errors", 1)
		return nil, err
	}
	return order, nil
}
