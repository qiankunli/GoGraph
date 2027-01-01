package cypher

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"
	"time"

	"github.com/qiankunli/GoGraph/cypher/ast"
	"github.com/qiankunli/GoGraph/cypher/exec"
	"github.com/qiankunli/GoGraph/cypher/expr"
	"github.com/qiankunli/GoGraph/cypher/funcs"
	"github.com/qiankunli/GoGraph/cypher/ir"
	"github.com/qiankunli/GoGraph/cypher/parser"
	"github.com/qiankunli/GoGraph/cypher/sema"
	"github.com/qiankunli/GoGraph/graph"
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
	source       GraphReader
	rows, bytes  int64
	collectItems int
	globalMem    *globalMemBudget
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

// WithBufferLimits returns a new engine with the native per-group collection
// limit and a shared byte ceiling across concurrent open results. Zero selects
// the corresponding native default. Close each result to release its charge.
func (e ReadOnlyEngine) WithBufferLimits(collectItems int, globalBytes int64) *ReadOnlyEngine {
	e.collectItems = collectItems
	e.globalMem = nil
	if limit := resolveGlobalMaxResultBytes(globalBytes); limit > 0 {
		e.globalMem = &globalMemBudget{limit: limit}
	}
	return &e
}

// Run builds a read-only plan against this snapshot. Close the result after checking Result.Err.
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
	b := &readerSource{GraphReader: e.source}
	reg := newNowAwareRegistry(&graphAwareRegistry{delegate: funcs.DefaultRegistry, node: b.node}, time.Now())
	opts := &buildOpts{reader: b, queryCtx: ctx, maxCollectItems: e.collectItems, maxResultRows: e.rows, maxResultBytes: e.bytes}

	op, cols, err := buildPlanEngine(plan, nil, nil, reg, params, nil, nil, opts)
	if err != nil {
		return nil, err
	}
	result := newResultWithLimit(exec.Run(ctx, op, cols), cols, nil, nil, nil, e.rows, e.bytes)
	result.globalMem = e.globalMem
	result.materialize()
	// A single oversized projected row now trips the shared operator guard
	// before the result drain. Preserve both error identities for callers.
	if err := result.Err(); errors.Is(err, exec.ErrProjectionRowTooLarge) {
		result.rowsErr = fmt.Errorf("%w: %w", ErrResultBytesExceeded, err)
	}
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
		case *ast.OptionalMatch:
			if len(v.Pattern.Paths) != 1 || len(v.Hints) > 0 {
				return fmt.Errorf("%w: OPTIONAL MATCH pattern", ErrUnsupportedReadPlan)
			}
			path = v.Pattern.Paths[0]
		case *ast.PathPattern:
			if v != path || v.Shortest != ast.ShortestNone {
				return fmt.Errorf("%w: path expression", ErrUnsupportedReadPlan)
			}
			steps, variable := 0, false
			for step := v.Head; step != nil; step = step.Next {
				if rel := step.Relationship; rel != nil {
					steps++
					if rel.Range != nil {
						if rel.Range.Max == nil {
							return fmt.Errorf("%w: unbounded path", ErrUnsupportedReadPlan)
						}
						variable = true
					}
				}
			}
			if variable && steps != 1 {
				return fmt.Errorf("%w: mixed path", ErrUnsupportedReadPlan)
			}
		case *ast.ExistsSubquery, *ast.CountSubquery, *ast.CollectSubquery, *ast.PatternComprehension, *ast.Call, *ast.CallSubquery:
			return fmt.Errorf("%w: %T", ErrUnsupportedReadPlan, n)
		}
	}
	return nil
}

func unsupportedRead(p ir.LogicalPlan) error {
	return fmt.Errorf("%w: %T", ErrUnsupportedReadPlan, p)
}

// readerSource supplies graph access to the shared operator builder. Its
// rows carry identity and endpoints until the common expression binder
// requests properties or a result column needs a complete entity.
type readerSource struct{ GraphReader }

func (b *readerSource) scan(label string) exec.Operator {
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

func (b *readerSource) expand(p *ir.Expand, child exec.Operator, schema map[string]int) (exec.Operator, error) {
	from, ok := schema[p.FromVar]
	if !ok || p.PathVar != "" {
		return nil, unsupportedRead(p)
	}
	siblings := make([]int, 0, len(p.SiblingRelVars))
	for _, name := range p.SiblingRelVars {
		col, ok := schema[name]
		if !ok {
			return nil, unsupportedRead(p)
		}
		siblings = append(siblings, col)
	}
	base := schemaWidth(schema)
	schema[p.RelVar] = base
	schema[p.ToVar] = base + 1
	return flatMapReader(child, func(ctx context.Context, row exec.Row, yield func(exec.Row, error) bool) bool {
		if expr.IsNull(row[from]) {
			return true
		}
		source, ok := row[from].(expr.NodeValue)
		if !ok {
			yield(nil, unsupportedRead(p))
			return false
		}
		id := source.ID
		for r := range b.incident(id, p.Direction) {
			if err := ctx.Err(); err != nil {
				yield(nil, err)
				return false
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
				return false
			}
		}
		return true
	}), nil
}

func (b *readerSource) incident(id uint64, dir ir.Direction) iter.Seq[Relationship] {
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

func (b *readerSource) node(id uint64) expr.NodeValue {
	return expr.NodeValue{ID: id, Labels: b.NodeLabels(id), Properties: b.NodeProperties(id)}
}

func (b *readerSource) HasNodeLabel(id uint64, label string) bool {
	return slices.Contains(b.NodeLabels(id), label)
}

func (b *readerSource) RelProperty(src expr.RelSource, key string) (expr.Value, bool) {
	return b.RelationshipProperty(src.Handle, key)
}

// bind applies the same scalar-use analysis as the LPG path. A nil use
// requires a complete entity, e.g. a bare RETURN or an opaque expression.
func (b *readerSource) bind(value expr.Value, u *nodeScalarUse, arena *pooledRowCtx) expr.Value {
	lazy := u != nil && !u.needsWholeNode && !u.hasScalarFnNeed()
	properties := u == nil || u.needsWholeNode || u.needsKeyNames || len(u.keys) > 0 || len(u.presenceKeys) > 0
	switch v := value.(type) {
	case expr.NodeValue:
		if lazy {
			if arena != nil {
				return arena.borrowLazy(v.ID, b)
			}
			return expr.NewLazyNodeValue(v.ID, b)
		}
		if properties {
			v.Properties = b.NodeProperties(v.ID)
		}
		if u == nil || u.needsWholeNode || u.needsLabels || u.needsLabelList {
			v.Labels = b.NodeLabels(v.ID)
		}
		return v
	case expr.RelationshipValue:
		if lazy {
			src := expr.RelSource{Handle: v.ID, ByHandle: true}
			if arena != nil {
				return arena.borrowLazyRel(v.ID, v.Type, src, b)
			}
			return expr.NewLazyRelationshipValue(v.ID, v.Type, src, b)
		}
		if properties {
			v.Properties = b.RelationshipProperties(v.ID)
		}
		return v
	default:
		return value
	}
}
