package cypher_test

import (
	"context"
	"errors"
	"iter"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/qiankunli/GoGraph/cypher"
	"github.com/qiankunli/GoGraph/cypher/exec"
	"github.com/qiankunli/GoGraph/cypher/expr"
	"github.com/qiankunli/GoGraph/cypher/funcs"
	"github.com/qiankunli/GoGraph/graph/adjlist"
	"github.com/qiankunli/GoGraph/graph/lpg"
)

// IDs deliberately have holes, and the same endpoints have two distinct calls.
type functionGraph struct {
	visits, closed, whole int
	keys                  []string
	cancel                context.CancelFunc
}

func (g *functionGraph) Nodes() iter.Seq[uint64] {
	return func(yield func(uint64) bool) {
		defer func() { g.closed++ }()
		for _, id := range []uint64{0, 49, 800, 900} {
			g.visits++
			if g.cancel != nil {
				g.cancel()
			}
			if !yield(id) {
				return
			}
		}
	}
}

func (*functionGraph) NodeLabels(id uint64) []string {
	if id == 900 {
		return []string{"File"}
	}
	return []string{"Function"}
}

var functionEdges = []cypher.Relationship{
	{ID: 19, StartID: 0, EndID: 49, Type: "calls"},
	{ID: 22, StartID: 0, EndID: 49, Type: "calls"},
	{ID: 35, StartID: 49, EndID: 49, Type: "calls"},
	{ID: 55, StartID: 49, EndID: 900, Type: "in_file"},
}

func (*functionGraph) Outgoing(id uint64) iter.Seq[cypher.Relationship] {
	return func(yield func(cypher.Relationship) bool) {
		for _, r := range functionEdges {
			if r.StartID == id && !yield(r) {
				return
			}
		}
	}
}

func (*functionGraph) Incoming(id uint64) iter.Seq[cypher.Relationship] {
	return func(yield func(cypher.Relationship) bool) {
		for _, r := range functionEdges {
			if r.EndID == id && !yield(r) {
				return
			}
		}
	}
}

func functionName(id uint64) expr.StringValue {
	return map[uint64]expr.StringValue{0: "main", 49: "Run", 800: "unused", 900: "lib.go"}[id]
}

func (g *functionGraph) NodeProperty(id uint64, key string) (expr.Value, bool) {
	g.keys = append(g.keys, key)
	if key == "name" {
		return functionName(id), true
	}
	return nil, false
}

func (g *functionGraph) NodeProperties(id uint64) expr.MapValue {
	g.whole++
	return expr.MapValue{"name": functionName(id)}
}

func (g *functionGraph) RelationshipProperty(id uint64, key string) (expr.Value, bool) {
	g.keys = append(g.keys, key)
	if key == "line" {
		return expr.IntegerValue(id), true
	}
	return nil, false
}

func (g *functionGraph) RelationshipProperties(id uint64) expr.MapValue {
	g.whole++
	return expr.MapValue{"line": expr.IntegerValue(id)}
}

func readRows(t *testing.T, g cypher.GraphReader, q string) []map[string]any {
	t.Helper()
	result, err := cypher.NewReadOnlyEngine(g).Run(t.Context(), q, map[string]expr.Value{"entry": expr.StringValue("main")})
	if err != nil {
		t.Fatal(err)
	}
	return collectReaderRows(t, result)
}

func collectReaderRows(t *testing.T, result *cypher.Result) []map[string]any {
	t.Helper()
	var rows []map[string]any
	for result.Next() {
		rows = append(rows, maps.Clone(result.Record()))
	}
	if err := result.Err(); err != nil {
		t.Error(err)
	}
	if err := result.Close(); err != nil {
		t.Error(err)
	}
	return rows
}

func TestReadOnlyGraphScalar(t *testing.T) {
	g := &functionGraph{}
	rows := readRows(t, g, "MATCH (a:Function {name:$entry})-[r:calls]->(b:Function) WHERE r.line > 20 RETURN b.name AS name, r.line AS line, a.absent AS missing")
	want := []map[string]any{{"name": expr.StringValue("Run"), "line": expr.IntegerValue(22), "missing": expr.Null}}
	if !reflect.DeepEqual(rows, want) || g.whole != 0 || !slices.Contains(g.keys, "line") {
		t.Fatalf("got %v, reads %+v", rows, g)
	}
}

func TestReadOnlyGraphPatterns(t *testing.T) {
	cases := []struct {
		query string
		want  []expr.Value
	}{
		{"MATCH (b)<-[r:calls]-(a {name:$entry}) RETURN DISTINCT startNode(r).name + endNode(r).name AS v", []expr.Value{expr.StringValue("mainRun")}},
		{"MATCH (a:Function) RETURN a.name AS v ORDER BY v", []expr.Value{expr.StringValue("Run"), expr.StringValue("main"), expr.StringValue("unused")}},
		{"MATCH (a)<-[:calls]-(b)-[:calls]->(c) RETURN c.name AS v", []expr.Value{expr.StringValue("Run"), expr.StringValue("Run")}},
		{"MATCH (a {name:'main'})-[:calls]->(b)-[:in_file]->(f) RETURN DISTINCT f.name AS v", []expr.Value{expr.StringValue("lib.go")}},
		{"MATCH (n)-[r:calls]-(m) RETURN r.line AS v ORDER BY v", []expr.Value{expr.IntegerValue(19), expr.IntegerValue(19), expr.IntegerValue(22), expr.IntegerValue(22), expr.IntegerValue(35)}},
		{"MATCH (n)-[r:calls]->(n) RETURN r.line AS v", []expr.Value{expr.IntegerValue(35)}},
		{"MATCH (n) RETURN n.name AS v ORDER BY n.name SKIP 1 LIMIT 2", []expr.Value{expr.StringValue("lib.go"), expr.StringValue("main")}},
	}
	for _, tc := range cases {
		t.Run(tc.query, func(t *testing.T) {
			rows := readRows(t, &functionGraph{}, tc.query)
			var got []expr.Value
			for _, r := range rows {
				got = append(got, r["v"].(expr.Value))
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReadOnlyGraphEntities(t *testing.T) {
	rows := readRows(t, &functionGraph{}, "MATCH (b)<-[r:calls]-(a {name:$entry}) RETURN r, a ORDER BY r.line")
	if len(rows) != 2 {
		t.Fatalf("got %v", rows)
	}
	for i, id := range []uint64{19, 22} {
		r := rows[i]["r"].(expr.RelationshipValue)
		a := rows[i]["a"].(expr.NodeValue)
		if r.StartID != 0 || r.EndID != 49 || r.ID != id || r.Type != "calls" || r.Properties["line"] != expr.IntegerValue(id) || a.ID != 0 || a.Properties["name"] != expr.StringValue("main") {
			t.Fatalf("got %v", rows[i])
		}
	}
}

func TestReadOnlyGraphRejectsBeforeScan(t *testing.T) {
	g := &functionGraph{}
	for _, tc := range []struct {
		query string
		err   error
	}{
		{"CREATE (n)", cypher.ErrWriteInReadOnlyTx},
		{"MATCH (n) DELETE n", cypher.ErrWriteInReadOnlyTx},
		{"MATCH (a)-[:calls*1..]->(b) RETURN b", cypher.ErrUnsupportedReadPlan},
		{"MATCH (n) WHERE EXISTS { MATCH (n)-->(m) } RETURN n", cypher.ErrUnsupportedReadPlan},
		{"MATCH (n) WHERE (n)-->() RETURN n", cypher.ErrUnsupportedReadPlan},
		{"MATCH p=(a)-[:calls*1..2]->(b)-->(c) RETURN p", cypher.ErrUnsupportedReadPlan},
		{"PROFILE MATCH (n) RETURN n", cypher.ErrUnsupportedReadPlan},
	} {
		_, err := cypher.NewReadOnlyEngine(g).Run(t.Context(), tc.query, nil)
		if !errors.Is(err, tc.err) || g.visits != 0 {
			t.Errorf("%s: got %v, visits %d", tc.query, err, g.visits)
		}
	}
}

func TestReadOnlyGraphStop(t *testing.T) {
	g := &functionGraph{}
	rows := readRows(t, g, "MATCH (n) RETURN n.name AS name LIMIT 1")
	if len(rows) != 1 || g.visits != 1 || g.closed != 1 {
		t.Fatalf("got %v, source %+v", rows, g)
	}
	for _, expected := range []error{context.Canceled, cypher.ErrResultRowsExceeded, cypher.ErrResultBytesExceeded} {
		g = &functionGraph{}
		ctx, cancel := context.WithCancel(t.Context())
		engine := cypher.NewReadOnlyEngine(g)
		switch {
		case errors.Is(expected, context.Canceled):
			g.cancel = cancel
		case errors.Is(expected, cypher.ErrResultRowsExceeded):
			engine = engine.WithResultLimits(1, 0)
		case errors.Is(expected, cypher.ErrResultBytesExceeded):
			engine = engine.WithResultLimits(0, 1)
		}
		r, err := engine.Run(ctx, "MATCH (n) RETURN n.name AS name", nil)
		if err == nil {
			err = r.Err()
			_ = r.Close()
		}
		cancel()
		if errors.Is(expected, cypher.ErrResultBytesExceeded) && !errors.Is(err, exec.ErrProjectionRowTooLarge) {
			t.Errorf("missing shared projection guard: %v", err)
		}
		if !errors.Is(err, expected) || g.closed != 1 {
			t.Errorf("want %v, got %v, closed %d", expected, err, g.closed)
		}
	}
}

// +case=The same query observes parallel calls and their stored endpoints through either source.
func TestReadOnlyGraphLPGParity(t *testing.T) {
	storage := lpg.New[string, float64](adjlist.Config{Weightless: true})
	native := cypher.NewEngine(storage)
	defer func() {
		if err := native.Close(); err != nil {
			t.Error(err)
		}
	}()
	setup, err := native.RunInTx(t.Context(), `CREATE (a:Function {name:'main'}), (b:Function {name:'Run'}),
 (c:Function {name:'unused'}), (f:File {name:'lib.go'}),
 (a)-[:calls {line:19}]->(b), (a)-[:calls {line:22}]->(b),
 (b)-[:calls {line:35}]->(b), (b)-[:in_file {line:55}]->(f)`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := setup.Close(); err != nil {
		t.Fatal(err)
	}
	snap := storage.BeginRead()
	defer storage.EndRead(snap)
	view := cypher.NewLPGReader(storage.ReadAt(snap))
	for _, q := range []string{
		"MATCH (n:Function) RETURN n.name AS name ORDER BY name",
		"MATCH (n:Function) RETURN count(n) AS total",
		"MATCH (n:Function) RETURN count(DISTINCT n) AS total",
		"MATCH (n)-[r:calls]->(m) RETURN sum(r.line) AS total",
		"MATCH (n)-[r:calls]->(m) WITH n.name AS src, count(*) AS total WHERE total > 1 RETURN src, total",
		"MATCH (n:Function) OPTIONAL MATCH (n)-[r:in_file]->(f) RETURN n.name AS src, f.name AS file ORDER BY src",
		"OPTIONAL MATCH (n:Missing) RETURN n",
		"MATCH (n:Function) WITH n WHERE n.name='main' RETURN n.name AS name",
		"MATCH (n)-[r:calls]->(m) RETURN n.name AS name, count(DISTINCT m) AS targets ORDER BY name",
		"MATCH (n)-[r:calls]->(m) RETURN size(collect(r.line)) AS count",
		"MATCH p=(a)-[:calls*1..2]->(b) RETURN b.name AS dst, length(p) AS hops ORDER BY hops",
		"MATCH p=(a)<-[r:calls]-(b) RETURN length(p) AS hops, r.line AS site ORDER BY site",
		"MATCH (a)-[r:calls]->(b) RETURN a.name AS a, r.line AS r, b.name AS b ORDER BY r",
		"MATCH (n:Function) WHERE n.name = 'absent' RETURN count(*) AS total",
		"MATCH (n)-[r:calls]->(m) WHERE r.line > 20 RETURN count(*) AS total",
		"MATCH (n)-[r:calls]->(m) WHERE n.name = 'main' RETURN n.name AS src, m.name AS dst, r.line AS site ORDER BY site DESC LIMIT 1",
		"MATCH (a)<-[r:calls]-(b) WHERE r.line IN [19,22] RETURN a.name AS dst, b.name AS src, r.line AS line ORDER BY line",
		"MATCH (a)-[:calls]->(b)-[:in_file]->(f) RETURN a.name AS src, f.name AS dst ORDER BY src, dst",
		"MATCH (a)-[r]->(b) RETURN type(r) AS kind, startNode(r).name AS src, endNode(r).name AS dst ORDER BY kind, src, dst",
	} {
		t.Run(q, func(t *testing.T) {
			result, err := native.Run(t.Context(), q, nil)
			if err != nil {
				t.Fatal(err)
			}
			want := collectReaderRows(t, result)
			if got := readRows(t, view, q); !reflect.DeepEqual(got, want) {
				t.Errorf("LPG reader %v, native %v", got, want)
			}
			got := readRows(t, &functionGraph{}, q)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("reader %v, LPG %v", got, want)
			}
		})
	}
}

func TestReadOnlyGraphCountRows(t *testing.T) {
	source := &functionGraph{}
	rows := readRows(t, source, "MATCH ()-[r:calls]->() WHERE r.line > 20 RETURN count(*) AS total")
	if len(rows) != 1 || rows[0]["total"] != expr.IntegerValue(2) || source.whole != 0 {
		t.Fatalf("count %v, whole property reads %d", rows, source.whole)
	}
}

// +case=Traversal can revisit a node using another edge, but cannot reuse an edge.
func TestReadOnlyGraphTrails(t *testing.T) {
	rows := readRows(t, &functionGraph{}, "MATCH p=(a:Function {name:'main'})-[:calls*1..3]-(a) RETURN p")
	if len(rows) != 4 {
		t.Fatalf("round trips: %v", rows)
	}
	for _, row := range rows {
		p := row["p"].(expr.PathValue)
		if p.Nodes[0].ID != 0 || p.Nodes[len(p.Nodes)-1].ID != 0 {
			t.Fatal(p)
		}
		seen := map[uint64]bool{}
		for _, edge := range p.Relationships {
			if seen[edge.ID] || edge.Properties["line"] != expr.IntegerValue(edge.ID) {
				t.Fatal(p)
			}
			seen[edge.ID] = true
		}
	}
	rows = readRows(t, &functionGraph{}, "MATCH p=(a:Function {name:'Run'})-[:calls*0..3]->(a) RETURN length(p) AS hops ORDER BY hops")
	if len(rows) != 2 || rows[0]["hops"] != expr.IntegerValue(0) || rows[1]["hops"] != expr.IntegerValue(1) {
		t.Fatal(rows)
	}
}

// +case=An optional predicate filters the inner rows without discarding the anchor.
func TestReadOnlyGraphOptional(t *testing.T) {
	rows := readRows(t, &functionGraph{}, "MATCH (n:Function) OPTIONAL MATCH (n)-[r:calls]->(m) WHERE r.line > 30 RETURN n.name AS name, r.line AS line ORDER BY name")
	if len(rows) != 3 || rows[0]["line"] != expr.IntegerValue(35) || rows[1]["line"] != expr.Null || rows[2]["line"] != expr.Null {
		t.Fatal(rows)
	}
}

type cancelTrail struct {
	*functionGraph
	stop   context.CancelFunc
	closed bool
}

func (g *cancelTrail) Outgoing(id uint64) iter.Seq[cypher.Relationship] {
	return func(yield func(cypher.Relationship) bool) {
		defer func() { g.closed = true }()
		for edge := range g.functionGraph.Outgoing(id) {
			g.stop()
			if !yield(edge) {
				return
			}
		}
	}
}

func TestReadOnlyGraphPathCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	g := &cancelTrail{functionGraph: &functionGraph{}, stop: cancel}
	r, err := cypher.NewReadOnlyEngine(g).Run(ctx, "MATCH p=(a)-[:calls*1..2]->(b) RETURN p", nil)
	if err == nil {
		err = r.Err()
		_ = r.Close()
	}
	if !errors.Is(err, context.Canceled) || !g.closed || g.functionGraph.closed != 1 {
		t.Fatalf("got %v, closed %v/%d", err, g.closed, g.functionGraph.closed)
	}
}

// +case=Both aggregate inputs and concurrent open results respect their budgets.
func TestReadOnlyGraphBufferLimits(t *testing.T) {
	engine := cypher.NewReadOnlyEngine(&functionGraph{}).WithBufferLimits(2, 6000)
	run := func(q string) *cypher.Result {
		t.Helper()
		r, err := engine.Run(t.Context(), q, map[string]expr.Value{"blob": expr.StringValue(string(make([]byte, 4096)))})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = r.Close() })
		return r
	}
	if err := run("MATCH (n) RETURN collect(n.name) AS names").Err(); !errors.Is(err, funcs.ErrCollectItemsExceeded) {
		t.Fatal(err)
	}
	const q = "MATCH (n) RETURN $blob AS blob LIMIT 1"
	first := run(q)
	if err := first.Err(); err != nil {
		t.Fatal(err)
	}
	second := run(q)
	if err := second.Err(); !errors.Is(err, cypher.ErrGlobalMemoryExceeded) {
		t.Fatal(err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := run(q).Err(); err != nil {
		t.Fatal(err)
	}
}
