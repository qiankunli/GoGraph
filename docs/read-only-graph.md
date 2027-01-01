# Query a caller-owned graph

Use [cypher.GraphReader](../cypher/reader.go) when your application already owns
an immutable property graph. The application supplies node IDs, adjacency,
labels, and properties. The engine reads those values directly during execution.
It never imports the snapshot into LPG.

```go
func callees(ctx context.Context, snapshot cypher.GraphReader, name string) ([]string, error) {
    engine := cypher.NewReadOnlyEngine(snapshot).WithResultLimits(1000, 1<<20)
    result, err := engine.Run(ctx,
        "MATCH (a:Function {name:$entry})-[:calls]->(b) RETURN b.name AS name",
        map[string]expr.Value{"entry": expr.StringValue(name)})
    if err != nil {
        return nil, err
    }
    defer result.Close()
    var names []string
    for result.Next() {
        if v, ok := result.Record()["name"].(expr.StringValue); ok {
            names = append(names, string(v))
        }
    }
    if err := result.Err(); err != nil {
        return nil, err
    }
    return names, nil
}
```

## Implementing the reader

- Enumerate every node once, including isolated nodes. IDs can be sparse.
  Each relationship has its own snapshot-wide ID, even when endpoints match.
- Yield the stored start and end IDs in both directions. A self-loop appears
  once in each iterator. Stop as soon as the iterator consumer returns false.
- Return detached values. A missing key yields `(nil, false)`. Full property
  maps must agree with the individual lookups. The engine can read a single
  key for `b.name`. Returning `b` needs its labels and complete property map.
- Keep the snapshot stable throughout the query. Concurrent queries require
  a reader that supports concurrent reads. The caller owns snapshot lifetime.

The [test reader](../cypher/reader_test.go) implements the interface and
compares query results with an LPG graph containing the same relationships.

## LPG snapshots

Use the same read-only engine with a pinned LPG snapshot.

```go
snap := storage.BeginRead()
defer storage.EndRead(snap)
source := cypher.NewLPGReader(storage.ReadAt(snap))
engine := cypher.NewReadOnlyEngine(source)
```

Construction assigns snapshot-local relationship IDs using one range per
nonempty outgoing row. Property lookups resolve the original slot on demand.
The first incoming traversal builds a reverse index. Release the reader before
ending the snapshot. Use the transactional engine when writing to LPG.

## Execution

Both engines build filters, projections, optional matches, and aggregates from the same logical
plan. The reader supplies scans, adjacency expansion, and entity values. Scalar
access uses the shared expression binder. A bare entity in the result owns its
properties. The common projection guard can stop an oversized row before later
columns are evaluated. In that case `errors.Is` recognises both
`cypher.ErrResultBytesExceeded` and `exec.ErrProjectionRowTooLarge`.

## Query boundary

Start with one MATCH path, optionally followed by correlated OPTIONAL MATCH
clauses. A path can contain fixed hops or a single bounded variable-length
expansion. Named paths expose nodes in traversal order and relationships in
stored orientation. Within a path a node may recur, but a relationship ID can
only be used once. Parallel edges count as separate relationships.

```cypher
MATCH p=(a:Function)-[:calls*1..3]->(b:Function)
WITH a.name AS caller, count(DISTINCT b) AS targets
WHERE targets > 1
RETURN caller, targets ORDER BY targets DESC
```

Scans start with Nodes(), so a selective predicate can still visit every
node. Bounded expansion walks adjacency depth-first and honours the shared
per-row and aggregate traversal limits. Use ORDER BY when order matters.
The engine supports label and type filters, WHERE, parameters, projections,
grouped aggregates, DISTINCT, SKIP and LIMIT. It buffers results under the
same row and byte limits as the native engine. Set `WithBufferLimits` to cap
items collected per group and bytes shared by concurrently open results.
Close each result to release its share of the engine budget.

Writes and schema updates return `cypher.ErrWriteInReadOnlyTx`. Unsupported
plans, including unbounded and mixed variable-length paths, subqueries and
procedures, return `cypher.ErrUnsupportedReadPlan` before a scan starts.
The [LPG engine](cypher.md) supports the full transactional query language.

## Reading topology without Cypher

Rooted walks need only `graph.Successors[N, E]` and its `Outgoing` method.
`graph.ForwardReader[N, E]` adds node enumeration, including isolates.
`graph.Reader[N, E]` adds incoming edges. Edges expose their stored source
and target while keeping the caller's own identity and payload.
`cypher.GraphReader` embeds this contract and adds property access.

CSR and LPG read views implement the forward contract. Use
`reader := graph.WithIncoming(view)` to index incoming edges on first use.
The index borrows a fixed source. Keep an LPG snapshot pinned until all
iteration finishes and discard the index with that snapshot. CSR enumerates
all row IDs, including empty rows. Choose the LPG view when sparse mapper
holes must be distinguished from isolated nodes.

## Composing views

`graph.Filter(reader, keep)` tests each edge in either direction and retains
all nodes. Use a stable predicate for the lifetime of the view.
`graph.Reverse(reader)` swaps endpoints. `graph.Undirect(reader)` visits the
original edges first, then the reversed non-loops. Each reciprocal or parallel
edge keeps its identity. Both direction views expose the stored edge through
`OrientedEdge.Original` and the direction through `Reversed`.

Views read rows lazily and stop when the caller stops. The underlying
reader may still build an index on its first incoming lookup. For a fixed
fixture with comparable edges, `graphtest.CheckReader` checks node membership,
edge multiplicity, orientation and early termination in both directions.
