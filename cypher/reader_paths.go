package cypher

import (
	"context"
	"slices"

	"github.com/qiankunli/GoGraph/cypher/exec"
	"github.com/qiankunli/GoGraph/cypher/expr"
	"github.com/qiankunli/GoGraph/cypher/ir"
)

// flatMapReader streams each input row's matches before pulling another input.
func flatMapReader(child exec.Operator, visit func(context.Context, exec.Row, func(exec.Row, error) bool) bool) exec.Operator {
	return &readerRows{child: child, rows: func(ctx context.Context, yield func(exec.Row, error) bool) {
		var row exec.Row
		for {
			ok, err := child.Next(&row)
			if err != nil {
				yield(nil, err)
				return
			}
			if !ok || !visit(ctx, row, yield) {
				return
			}
		}
	}}
}

// namedPath reconstructs the chain in traversal order. Incoming relationships
// keep their stored orientation even when their end node precedes their start.
func (b *readerSource) namedPath(p *ir.NamedPath, child exec.Operator, schema map[string]int, steps []pathChainStep) (exec.Operator, error) {
	if len(steps) == 0 || len(steps)+1 != len(p.Chain) {
		return nil, unsupportedRead(p)
	}

	schema[p.PathName] = schemaWidth(schema)
	return flatMapReader(child, func(_ context.Context, row exec.Row, yield func(exec.Row, error) bool) bool {
		start, ok := row[steps[0].srcCol].(expr.NodeValue)
		if !ok {
			yield(nil, unsupportedRead(p))
			return false
		}
		path := expr.PathValue{Nodes: []expr.NodeValue{b.node(start.ID)}}
		for _, s := range steps {
			rel, relOK := row[s.edgeCol].(expr.RelationshipValue)
			dst, nodeOK := row[s.dstCol].(expr.NodeValue)
			if !relOK || !nodeOK {
				yield(nil, unsupportedRead(p))
				return false
			}
			rel.Properties = b.RelationshipProperties(rel.ID)
			path.Relationships = append(path.Relationships, rel)
			path.Nodes = append(path.Nodes, b.node(dst.ID))
		}
		return yield(append(row[:len(row):len(row)], path), nil)
	}), nil
}

// paths walks a bounded trail directly over adjacency. Only relationships
// are unique within the trail. Nodes can recur, including on a self-loop.
// +spec=Parallel edges remain distinct and every returned path owns its slices.
// +link=component://docs/read-only-graph.md
func (b *readerSource) paths(p *ir.VarLengthExpand, child exec.Operator, schema map[string]int) (exec.Operator, error) {
	from, ok := schema[p.FromVar]
	if !ok || len(p.ExcludedRelVars) != 0 {
		return nil, unsupportedRead(p)
	}
	base := schemaWidth(schema)
	schema[p.RelVar] = base
	schema[p.ToVar] = base + 1
	if p.PathVar != "" {
		schema[p.PathVar] = base + 2
	}
	total := 0
	return flatMapReader(child, func(ctx context.Context, row exec.Row, yield func(exec.Row, error) bool) bool {
		if expr.IsNull(row[from]) {
			return true
		}
		root, ok := row[from].(expr.NodeValue)
		if !ok {
			yield(nil, unsupportedRead(p))
			return false
		}
		ids := []uint64{root.ID}
		var edges []expr.RelationshipValue
		used := make(map[uint64]bool)
		visited := 0
		var walk func(uint64) bool
		walk = func(id uint64) bool {
			if err := ctx.Err(); err != nil {
				yield(nil, err)
				return false
			}
			if len(edges) >= p.MinDepth {
				list := make(expr.ListValue, len(edges))
				for i, edge := range edges {
					list[i] = edge
				}
				out := row[:len(row):len(row)]
				out = append(out, list, expr.NodeValue{ID: id})
				if p.PathVar != "" {
					path := expr.PathValue{Relationships: slices.Clone(edges), Nodes: make([]expr.NodeValue, len(ids))}
					for i, node := range ids {
						path.Nodes[i] = b.node(node)
					}
					out = append(out, path)
				}
				if !yield(out, nil) {
					return false
				}
			}
			if len(edges) >= p.MaxDepth {
				return true
			}
			for r := range b.incident(id, p.Direction) {
				if err := ctx.Err(); err != nil {
					yield(nil, err)
					return false
				}
				visited++
				total++
				if visited > exec.DefaultVarLenMaxEdgesTraversed || total > exec.DefaultVarLenMaxTotalEdgesTraversed {
					yield(nil, exec.ErrVarLenCapExceeded)
					return false
				}
				if used[r.ID] || len(p.RelTypes) > 0 && !slices.Contains(p.RelTypes, r.Type) {
					continue
				}
				dst := r.EndID
				if id == dst {
					dst = r.StartID
				}
				used[r.ID] = true
				ids = append(ids, dst)
				edges = append(edges, expr.RelationshipValue{ID: r.ID, StartID: r.StartID, EndID: r.EndID, Type: r.Type, Properties: b.RelationshipProperties(r.ID)})
				if !walk(dst) {
					return false
				}
				ids = ids[:len(ids)-1]
				edges = edges[:len(edges)-1]
				delete(used, r.ID)
			}
			return true
		}
		return walk(root.ID)
	}), nil
}
