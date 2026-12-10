# entpartialindex

[![Go Reference](https://pkg.go.dev/badge/github.com/ubgo/entx/entpartialindex.svg)](https://pkg.go.dev/github.com/ubgo/entx/entpartialindex)
[![Go 1.26+](https://img.shields.io/badge/go-1.26%2B-00ADD8)](https://go.dev)
[![ent v0.14.x](https://img.shields.io/badge/ent-v0.14.x-7e3aed)](https://entgo.io)

**Stop [ent](https://entgo.io)'s auto-migration from rebuilding your Postgres partial indexes on every start.** A small migration `DiffHook` plus two test helpers, so `client.Schema.Create` plans zero changes on a database that is already at your schemas.

```bash
go get github.com/ubgo/entx/entpartialindex
```

## The problem

You declare a partial index the plain way, so every database you test on can parse it:

```go
func (Ticket) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("status").Annotations(entsql.IndexWhere("status IN ('open', 'waiting')")),
	}
}
```

Postgres stores that predicate in its own spelling:

```
((status)::text = ANY ((ARRAY['open'::character varying, 'waiting'::character varying])::text[]))
```

Atlas, which runs ent's `Schema.Create`, compares predicates as text. The two never match, so every run reports a `ModifyIndex` and ent drops and builds the index again, even with `WithDropIndex(false)`. On a large table that is a long lock at every deploy, and several processes starting together all do it.

What does not work:

| Approach | Problem |
| --- | --- |
| Write the stored form into `IndexWhere` | SQLite cannot parse the casts, and Postgres stores a casted `IN` as yet another text. |
| Drop "predicate-only" `ModifyIndex` changes after the diff | The same change also carries a new method, `INCLUDE` columns, storage parameters and `NULLS NOT DISTINCT`: those would be hidden too. |
| Normalize both sides automatically | A heuristic: it can read two different predicates as one and hide a real change. |

## The fix

Keep, next to your schemas, a map from each predicate to the text Postgres stores for it. Before Atlas compares, the hook sets the inspected predicate back to your text when it is exactly that stored form. Everything else is judged as usual: a predicate that really changed, another method or other `INCLUDE` columns still put the index right.

```go
import "github.com/ubgo/entx/entpartialindex"

// StoredPredicates: every partial index predicate of the schemas -> the text Postgres stores for it.
var StoredPredicates = map[string]string{
	"status IN ('open', 'waiting')": "((status)::text = ANY ((ARRAY['open'::character varying, 'waiting'::character varying])::text[]))",
	"assignee <> ''":                "((assignee)::text <> ''::text)",
	"closed_at IS NULL":             "(closed_at IS NULL)", // stored as written: a guard, see below
}

drv := entsql.OpenDB(dialect.Postgres, db)
client := ent.NewClient(ent.Driver(drv))
err := client.Schema.Create(ctx,
	entpartialindex.WithStoredPredicates(drv, StoredPredicates),
)
```

`WithStoredPredicates` does nothing on another dialect, so the same call runs against SQLite in tests. To compose with other hooks (for example [entskiptable](../entskiptable)), use `schema.WithDiffHook(entpartialindex.Hook(StoredPredicates), ...)`.

### Finding a stored form

Create the index once and read what Postgres kept:

```sql
SELECT indexrelid::regclass AS index, pg_get_expr(indpred, indrelid) AS stored
FROM pg_index WHERE indpred IS NOT NULL;
```

Use `stored` exactly as printed. `MismatchedForms` tells you when a value does not say the same as its key.

### Guard the map in a plain test

```go
func TestStoredPredicates(t *testing.T) {
	if missing := entpartialindex.MissingForms(migrate.Tables, StoredPredicates); len(missing) != 0 {
		t.Fatalf("partial indexes without a stored form: %v", missing)
	}
	if bad := entpartialindex.MismatchedForms(StoredPredicates); len(bad) != 0 {
		t.Fatalf("stored forms that do not match their key: %v", bad)
	}
	if n := entpartialindex.PartialPredicateCount(migrate.Tables); n != len(StoredPredicates) {
		t.Fatalf("%d predicates, %d stored forms", n, len(StoredPredicates))
	}
}
```

`migrate.Tables` is your generated `ent/migrate` package. The test needs no database: a new partial index without an entry, or an entry whose key was edited without its value, fails it. A predicate Postgres stores as written (`closed_at IS NULL`) still gets an entry, its bracketed form: Atlas already accepts it, so the entry does nothing at runtime, but a later edit that adds an `IN` or a string compare then fails the test until its form is added.

## API

```go
// WithStoredPredicates installs Hook on Postgres; a no-op on other dialects.
func WithStoredPredicates(drv interface{ Dialect() string }, stored map[string]string) schema.MigrateOption

// Hook is the diff hook itself, for composing with other hooks.
func Hook(stored map[string]string) schema.DiffHook

// MatchStoredPredicates rewrites current in place (what Hook does before the diff).
func MatchStoredPredicates(current, desired *atlas.Schema, stored map[string]string)

// MissingForms lists "table.index: predicate" for every partial index without an entry.
func MissingForms(tables []*schema.Table, stored map[string]string) []string

// MismatchedForms lists every entry whose value does not say the same as its key.
func MismatchedForms(stored map[string]string) []string

// NormalizePredicate undoes the Postgres spelling (casts, = ANY (ARRAY[...]), brackets).
func NormalizePredicate(p string) string

// PartialIndexCount and PartialPredicateCount count partial indexes and distinct predicates.
func PartialIndexCount(tables []*schema.Table) int
func PartialPredicateCount(tables []*schema.Table) int
```

## Tests

The unit tests need nothing. The Postgres test proves the trap and the fix on a real server: it runs `Schema.Create` on a fresh schema, shows that a second run without the hook plans changes, that one with the hook plans none, and that a really changed predicate is still applied.

```bash
ENTPARTIALINDEX_POSTGRES_DSN='postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable' \
  go test -count=1 ./...
```

Without the variable the Postgres test is skipped.

## Compatibility

| | Version |
| --- | --- |
| Go | 1.26+ |
| [entgo.io/ent](https://entgo.io) | v0.14.x |
| [ariga.io/atlas](https://atlasgo.io) | v1.2.x |
| Postgres | 14 to 18 (tested on 17 and 18) |
