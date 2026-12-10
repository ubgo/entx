package entpartialindex_test

import (
	"context"
	"database/sql"

	"entgo.io/ent/dialect"
	entsqldrv "entgo.io/ent/dialect/sql"
	entschema "entgo.io/ent/dialect/sql/schema"

	"github.com/ubgo/entx/entpartialindex"
)

// A project keeps the stored form of every partial index predicate next to
// its schemas and passes the map to Schema.Create. With a generated client
// the call is client.Schema.Create(ctx, entpartialindex.WithStoredPredicates(drv, storedPredicates)).
func ExampleWithStoredPredicates() {
	storedPredicates := map[string]string{
		// entsql.IndexWhere("status IN ('open', 'waiting')") on a varchar column
		"status IN ('open', 'waiting')": "((status)::text = ANY ((ARRAY['open'::character varying, 'waiting'::character varying])::text[]))",
		// entsql.IndexWhere("closed_at IS NULL"): stored as written, kept as a guard
		"closed_at IS NULL": "(closed_at IS NULL)",
	}
	var db *sql.DB // the app's pool
	if db == nil {
		return
	}
	drv := entsqldrv.OpenDB(dialect.Postgres, db)
	m, err := entschema.NewMigrate(drv, entpartialindex.WithStoredPredicates(drv, storedPredicates))
	if err != nil {
		return
	}
	_ = m.Create(context.Background(), ticketsTable()...)
	// Output:
}
