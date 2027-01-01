package cypher

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"
	"time"

	"github.com/FlavioCFOliveira/GoGraph/cypher/ast"
	"github.com/FlavioCFOliveira/GoGraph/cypher/exec"
	"github.com/FlavioCFOliveira/GoGraph/cypher/expr"
	"github.com/FlavioCFOliveira/GoGraph/cypher/funcs"
	"github.com/FlavioCFOliveira/GoGraph/cypher/ir"
	"github.com/FlavioCFOliveira/GoGraph/cypher/parser"
	"github.com/FlavioCFOliveira/GoGraph/cypher/sema"
	"github.com/FlavioCFOliveira/GoGraph/graph"
)

// Relationship identifies one stored edge. ID is unique across the snapshot,
// including parallel edges. Incoming traversal preserves the stored direction.
type Relationship struct {
	ID, StartID, EndID uint64
	Type               string
}

// Source returns the stored start node.
func (r Relationship) Source() uint64 { return r.StartID }

// Target returns the stored end node.
func (r Relationship) Target() uint64 { return r.EndID }

// GraphReader supplies an immutable property graph. Enumerate each node
// (including isolates) once and each incident relationship once per direction.
// IDs may be sparse. Iterators must stop on a false yield. Concurrent calls
// to Run require a concurrency-safe reader.
//
// Properties must be detached Cypher values. A missing key returns (nil, false).
// Whole-property maps and labels must be safe for the caller to retain.
// +spec=The caller owns the snapshot. External reads never import its topology or properties into LPG.
// +link=component://docs/read-only-graph.md
type GraphReader interface {
	graph.Reader[uint64, Relationship]
	NodeLabels(id uint64) []string
	NodeProperty(id uint64, key string) (expr.Value, bool)
	RelationshipProperty(id uint64, key string) (expr.Value, bool)
	NodeProperties(id uint64) expr.MapValue
	RelationshipProperties(id uint64) expr.MapValue
}

// ErrUnsupportedReadPlan identifies a query outside the external reader's
// supported subset. No graph iteration starts for a rejected plan.
var ErrUnsupportedReadPlan = errors.New("cypher: unsupported external graph read plan")

// ReadOnlyEngine executes Cypher directly over a caller-owned snapshot.
// It holds no storage, transaction state or copy of the graph.
type ReadOnlyEngine struct {
	source      GraphReader
	rows, bytes int64
}

// NewReadOnlyEngine uses the same result limits as NewEngine.
func NewReadOnlyEngine(source GraphReader) *ReadOnlyEngine {
	return &ReadOnlyEngine{source: source, rows: DefaultMaxResultRows, bytes: DefaultMaxResultBytes}
}

// WithResultLimits returns a new engine with per-result row and byte limits.
// Zero selects the default. Use MaxResultRowsUnlimited or MaxResultBytesUnlimited
// to explicitly disable the corresponding limit.
func (e ReadOnlyEngine) WithResultLimits(rows, bytes int64) *ReadOnlyEngine {
	e.rows, e.bytes = resolveMaxResultRows(rows), resolveMaxResultBytes(bytes)
	return &e
}

// Run supports labelled scans, fixed-length patterns, predicates, projections,
// DISTINCT, ORDER BY, SKIP and LIMIT. Close the result after checking Result.Err.
func (e *ReadOnlyEngine) Run(ctx context.Context, query string, params map[string]expr.Value) (*Result, error) {
	if e.source == nil {
		return nil, errors.New("cypher: missing graph reader")
	}
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if queryWritesGraph(query) || ir.IsDDL(query) {
		return nil, ErrWriteInReadOnlyTx
	}
	q, mode, err := parser.ParseStatementContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("cypher: parse: %w", err)
	}
	if mode != parser.PlanModeNone {
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedReadPlan, mode)
	}
	if err := sema.MapToBolt(sema.Analyse(q)); err != nil {
		return nil, err
	}
	plan, err := ir.FromAST(q)
	if err != nil {
		return nil, fmt.Errorf("cypher: translate: %w", err)
	}
	if ir.ContainsWrite(plan) {
		return nil, ErrWriteInReadOnlyTx
	}
	if err := checkReaderQuery(q); err != nil {
		return nil, err
	}
	if _, ok := plan.(*ir.ProduceResults); !ok {
		return nil, unsupportedRead(plan)
	}
	if err := checkParamPresence(sema.CollectParamNames(q), params); err != nil {
		return nil, err
	}
	if err := sema.CheckParams(sema.InferParamTypes(plan), params); err != nil {
		return nil, err
	}
	b := &readerPlan{GraphReader: e.source, params: params}
	b.reg = newNowAwareRegistry(&graphAwareRegistry{delegate: funcs.DefaultRegistry, node: b.node}, time.Now())
	opts := &buildOpts{reader: b, queryCtx: ctx, maxResultRows: e.rows, maxResultBytes: e.bytes}

	op, cols, err := buildPlanEngine(plan, nil, nil, b.reg, params, nil, nil, opts)
	if err != nil {
		return nil, err
	}
	result := newResultWithLimit(exec.Run(ctx, op, cols), cols, nil, nil, nil, e.rows, e.bytes)
	result.materialize()
	return result, nil
}

// Only the path declared by MATCH can drive expansion. Pattern expressions
// require a separate subquery evaluator and must never become a no-op filter.
func checkReaderQuery(q ast.Query) error {
	var path *ast.PathPattern
	for n := range ast.Walk(q) {
		switch v := n.(type) {
		case *ast.Match:
			if path != nil || len(v.Pattern.Paths) != 1 || len(v.Hints) > 0 {
				return fmt.Errorf("%w: expected one MATCH path without hints", ErrUnsupportedReadPlan)
			}
			path = v.Pattern.Paths[0]
		case *ast.PathPattern:
			if v != path || v.Variable != nil || v.Shortest != ast.ShortestNone {
				return fmt.Errorf("%w: path expression", ErrUnsupportedReadPlan)
			}
		case *ast.OptionalMatch, *ast.ExistsSubquery, *ast.CountSubquery, *ast.CollectSubquery, *ast.PatternComprehension, *ast.Call, *ast.CallSubquery:
			return fmt.Errorf("%w: %T", ErrUnsupportedReadPlan, n)
		}
	}
	return nil
}

func unsupportedRead(p ir.LogicalPlan) error {
	return fmt.Errorf("%w: %T", ErrUnsupportedReadPlan, p)
}

// readerPlan binds snapshot IDs until an expression actually observes an
// entity. The regular result operators own sorting, limits and column layout.
type readerPlan struct {
	GraphReader
	params map[string]expr.Value
	names  []string
	reg    expr.FunctionRegistry
}

func (b *readerPlan) project(ctx context.Context, p *ir.Projection, schema map[string]int) (exec.Operator, error) {
	child, err := b.match(ctx, p.Child)
	if err != nil {
		return nil, err
	}
	items := make([]exec.ProjectionItem, len(p.Items))
	for i, item := range p.Items {
		if item.Expr == nil {
			return nil, unsupportedRead(p)
		}
		schema[item.Name] = i
		items[i] = exec.ProjectionItem{Alias: item.Name, Eval: b.evaluate(ctx, item.Expr)}
	}
	return exec.NewProject(child, items)
}

func (b *readerPlan) match(ctx context.Context, plan ir.LogicalPlan) (exec.Operator, error) {
	switch p := plan.(type) {
	case *ir.AllNodesScan:
		b.names = append(b.names, p.NodeVar)
		return b.scan(""), nil
	case *ir.NodeByLabelScan:
		b.names = append(b.names, p.NodeVar)
		return b.scan(p.Label), nil
	case *ir.Selection:
		if p.PredicateExpr == nil {
			return nil, unsupportedRead(plan)
		}
		child, err := b.match(ctx, p.Child)
		if err != nil {
			return nil, err
		}
		return exec.NewFilter(child, b.evaluate(ctx, p.PredicateExpr)), nil
	case *ir.Expand:
		child, err := b.match(ctx, p.Child)
		if err != nil {
			return nil, err
		}
		return b.expand(p, child)
	default:
		return nil, unsupportedRead(plan)
	}
}

func (b *readerPlan) scan(label string) exec.Operator {
	return &readerRows{rows: func(ctx context.Context, yield func(exec.Row, error) bool) {
		for id := range b.Nodes() {
			if err := ctx.Err(); err != nil {
				yield(nil, err)
				return
			}
			if label != "" && !b.HasNodeLabel(id, label) {
				continue
			}
			if !yield(exec.Row{expr.NodeValue{ID: id}}, nil) {
				return
			}
		}
	}}
}

func (b *readerPlan) expand(p *ir.Expand, child exec.Operator) (exec.Operator, error) {
	from := slices.Index(b.names, p.FromVar)
	if from < 0 || p.PathVar != "" {
		return nil, unsupportedRead(p)
	}
	siblings := make([]int, 0, len(p.SiblingRelVars))
	for _, name := range p.SiblingRelVars {
		col := slices.Index(b.names, name)
		if col < 0 {
			return nil, unsupportedRead(p)
		}
		siblings = append(siblings, col)
	}
	b.names = append(b.names, p.RelVar, p.ToVar)
	return &readerRows{child: child, rows: func(ctx context.Context, yield func(exec.Row, error) bool) {
		var row exec.Row
		for {
			ok, err := child.Next(&row)
			if err != nil {
				yield(nil, err)
				return
			}
			if !ok {
				return
			}
			source, ok := row[from].(expr.NodeValue)
			if !ok {
				yield(nil, unsupportedRead(p))
				return
			}
			id := source.ID
			for r := range b.incident(id, p.Direction) {
				if err := ctx.Err(); err != nil {
					yield(nil, err)
					return
				}
				if len(p.RelTypes) > 0 && !slices.Contains(p.RelTypes, r.Type) {
					continue
				}
				if slices.ContainsFunc(siblings, func(i int) bool {
					prior, bound := row[i].(expr.RelationshipValue)
					return bound && prior.ID == r.ID
				}) {
					continue
				}
				dst := r.EndID
				if id == r.EndID {
					dst = r.StartID
				}
				rel := expr.RelationshipValue{ID: r.ID, Type: r.Type, StartID: r.StartID, EndID: r.EndID}
				if !yield(append(row[:len(row):len(row)], rel, expr.NodeValue{ID: dst}), nil) {
					return
				}
			}
		}
	}}, nil
}

func (b *readerPlan) incident(id uint64, dir ir.Direction) iter.Seq[Relationship] {
	return func(yield func(Relationship) bool) {
		if dir != ir.DirectionIncoming {
			for r := range b.Outgoing(id) {
				if !yield(r) {
					return
				}
			}
		}
		if dir != ir.DirectionOutgoing {
			for r := range b.Incoming(id) {
				if dir == ir.DirectionBoth && r.StartID == id {
					continue
				}
				if !yield(r) {
					return
				}
			}
		}
	}
}

// readerRows bridges a push iterator to the execution pipeline. An early
// LIMIT, cancellation or downstream error must unwind the suspended iterator.
type readerRows struct {
	child exec.Operator
	rows  func(context.Context, func(exec.Row, error) bool)
	next  func() (exec.Row, error, bool)
	stop  func()
	check func() error
}

func (r *readerRows) Init(ctx context.Context) error {
	if r.child != nil {
		if err := r.child.Init(ctx); err != nil {
			return err
		}
	}
	r.check = ctx.Err
	r.next, r.stop = iter.Pull2(func(yield func(exec.Row, error) bool) { r.rows(ctx, yield) })
	return nil
}

func (r *readerRows) Next(out *exec.Row) (bool, error) {
	if err := r.check(); err != nil {
		return false, err
	}
	row, err, ok := r.next()
	*out = row
	return ok && err == nil, err
}

func (r *readerRows) Close() error {
	if r.stop != nil {
		r.stop()
	}
	if r.child != nil {
		return r.child.Close()
	}
	return nil
}

func (b *readerPlan) node(id uint64) expr.NodeValue {
	return expr.NodeValue{ID: id, Labels: b.NodeLabels(id), Properties: b.NodeProperties(id)}
}

func (b *readerPlan) HasNodeLabel(id uint64, label string) bool {
	return slices.Contains(b.NodeLabels(id), label)
}

func (b *readerPlan) RelProperty(src expr.RelSource, key string) (expr.Value, bool) {
	return b.RelationshipProperty(src.Handle, key)
}

func (b *readerPlan) evaluate(ctx context.Context, x ast.Expression) func(exec.Row) (expr.Value, error) {
	layout := expr.NewRowLayout(b.names)
	uses, all := analyseNodeScalarUse(x)
	names := b.names
	return func(row exec.Row) (expr.Value, error) {
		slots := make([]expr.Value, len(names))
		for i, name := range names {
			u := uses[name]
			if !all && u == nil {
				continue
			}
			lazy := !all && !u.needsWholeNode && !u.hasScalarFnNeed()
			properties := all || u.needsWholeNode || u.needsKeyNames || len(u.keys) > 0 || len(u.presenceKeys) > 0
			switch v := row[i].(type) {
			case expr.NodeValue:
				if lazy {
					slots[i] = expr.NewLazyNodeValue(v.ID, b)
					continue
				}
				if properties {
					v.Properties = b.NodeProperties(v.ID)
				}
				if all || u.needsWholeNode || u.needsLabels || u.needsLabelList {
					v.Labels = b.NodeLabels(v.ID)
				}
				slots[i] = v
			case expr.RelationshipValue:
				if lazy {
					slots[i] = expr.NewLazyRelationshipValue(v.ID, v.Type, expr.RelSource{Handle: v.ID, ByHandle: true}, b)
					continue
				}
				if properties {
					v.Properties = b.RelationshipProperties(v.ID)
				}
				slots[i] = v
			}
		}
		return expr.EvalWith(ctx, x, expr.NewRowContext(layout, slots), b.params, b.reg, nil, nil)
	}
}
