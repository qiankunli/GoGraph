package search

import (
	"context"
	"slices"

	"github.com/FlavioCFOliveira/GoGraph/graph"
)

// BFSFrom visits the reachable vertices in breadth-first order. The caller
// supplies a known root. No node scan or dense ID space is required. Returning
// false stops before opening the current vertex's outgoing iterator.
// +link=component://docs/algorithms.md#traversing-a-reader
func BFSFrom[N comparable, E graph.Edge[N]](ctx context.Context, g graph.ForwardReader[N, E], src N, visit func(N, int) bool) error {
	seen := map[N]bool{src: true}
	current := []N{src}
	var next []N
	for depth := 0; len(current) != 0; depth++ {
		for _, node := range current {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !visit(node, depth) {
				return nil
			}
			for edge := range g.Outgoing(node) {
				if err := ctx.Err(); err != nil {
					return err
				}
				dst := edge.Target()
				if !seen[dst] {
					seen[dst] = true
					next = append(next, dst)
				}
			}
		}
		current, next = next, current[:0]
	}
	return ctx.Err()
}

// DFSFrom visits a known root and its descendants in depth-first preorder,
// following the reader's outgoing order. Returning false ends the walk.
func DFSFrom[N comparable, E graph.Edge[N]](ctx context.Context, g graph.ForwardReader[N, E], src N, visit func(N, int) bool) error {
	return walkDepthFirst(ctx, g, src, visit, nil)
}

// ReversePostorderFrom returns the reachable vertices in decreasing DFS
// finish time, starting with the supplied root. Cancellation discards the
// partial order.
func ReversePostorderFrom[N comparable, E graph.Edge[N]](ctx context.Context, g graph.ForwardReader[N, E], src N) ([]N, error) {
	var order []N
	err := walkDepthFirst(ctx, g, src, nil, func(node N) { order = append(order, node) })
	if err != nil {
		return nil, err
	}
	slices.Reverse(order)
	return order, nil
}

func walkDepthFirst[N comparable, E graph.Edge[N]](ctx context.Context, g graph.ForwardReader[N, E], src N, visit func(N, int) bool, finish func(N)) error {
	type step struct {
		node  N
		depth int
		exit  bool
	}
	seen := make(map[N]bool)
	stack := []step{{node: src}}
	for len(stack) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if top.exit {
			finish(top.node)
			continue
		}
		if seen[top.node] {
			continue
		}
		// Discover on pop. An earlier sibling may reach a pending sibling first,
		// changing both its DFS parent and its finish time.
		seen[top.node] = true
		if visit != nil && !visit(top.node, top.depth) {
			return nil
		}
		if finish != nil {
			stack = append(stack, step{node: top.node, exit: true})
		}
		start := len(stack)
		for edge := range g.Outgoing(top.node) {
			if err := ctx.Err(); err != nil {
				return err
			}
			dst := edge.Target()
			if !seen[dst] {
				stack = append(stack, step{node: dst, depth: top.depth + 1})
			}
		}
		slices.Reverse(stack[start:])
	}
	return ctx.Err()
}
