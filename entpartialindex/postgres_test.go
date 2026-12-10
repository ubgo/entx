package entpartialindex_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	atlas "ariga.io/atlas/sql/schema"
	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/entsql"
	entsqldrv "entgo.io/ent/dialect/sql"
	entschema "entgo.io/ent/dialect/sql/schema"
	"entgo.io/ent/schema/field"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/ubgo/entx/entpartialindex"
)

// dsnEnv names the Postgres the integration test runs on, for example
// postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable. The
// test makes a schema of its own there and drops it at the end.
const dsnEnv = "ENTPARTIALINDEX_POSTGRES_DSN"

// stored is the map a project keeps beside its schemas: each partial index
// predicate of ticketsTable and the text Postgres stores for it.
var stored = map[string]string{
	"status IN ('open', 'waiting')": "((status)::text = ANY ((ARRAY['open'::character varying, 'waiting'::character varying])::text[]))",
	"assignee <> ''":                "((assignee)::text <> ''::text)",
	"closed_at IS NULL":             "(closed_at IS NULL)",
}

// ticketsTable is a table with three partial indexes, the shapes that trip
// Atlas: an IN list, a string compare and an IS NULL.
func ticketsTable() []*entschema.Table {
	id := &entschema.Column{Name: "id", Type: field.TypeInt, Increment: true}
	status := &entschema.Column{Name: "status", Type: field.TypeString}
	assignee := &entschema.Column{Name: "assignee", Type: field.TypeString}
	closed := &entschema.Column{Name: "closed_at", Type: field.TypeTime, Nullable: true}
	t := &entschema.Table{
		Name:       "tickets",
		Columns:    []*entschema.Column{id, status, assignee, closed},
		PrimaryKey: []*entschema.Column{id},
		Indexes: []*entschema.Index{
			{Name: "ticket_status_open", Columns: []*entschema.Column{status}, Annotation: &entsql.IndexAnnotation{Where: "status IN ('open', 'waiting')"}},
			{Name: "ticket_assignee", Unique: true, Columns: []*entschema.Column{assignee, status}, Annotation: &entsql.IndexAnnotation{Where: "assignee <> ''"}},
			{Name: "ticket_open", Columns: []*entschema.Column{id}, Annotation: &entsql.IndexAnnotation{Where: "closed_at IS NULL"}},
		},
	}
	return []*entschema.Table{t}
}

// TestStoredFormsComplete is the check a project runs in a plain go test:
// every partial index has a stored form, and every form says the same as its
// key.
func TestStoredFormsComplete(t *testing.T) {
	tables := ticketsTable()
	if missing := entpartialindex.MissingForms(tables, stored); len(missing) != 0 {
		t.Fatalf("partial indexes without a stored form: %v", missing)
	}
	if bad := entpartialindex.MismatchedForms(stored); len(bad) != 0 {
		t.Fatalf("stored forms that do not match their key: %v", bad)
	}
	if n := entpartialindex.PartialPredicateCount(tables); n != len(stored) {
		t.Fatalf("%d predicates, %d stored forms", n, len(stored))
	}
}

// TestPostgresSecondRunChangesNothing runs Schema.Create three times on a
// fresh Postgres schema. Without the hook the second run rebuilds every
// partial index whose stored text differs from the schema's (the trap this
// package exists for); with it a second run plans nothing.
func TestPostgresSecondRunChangesNothing(t *testing.T) {
	dsn := os.Getenv(dsnEnv)
	if dsn == "" {
		t.Skipf("%s not set: no Postgres to run on", dsnEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db := openSchema(ctx, t, dsn)

	// First run: creates the table and its indexes.
	if n := create(ctx, t, db, false); n == 0 {
		t.Fatal("first run planned no change on an empty schema")
	}
	// Without the hook: Atlas reads the stored predicates as changes.
	if n := create(ctx, t, db, false); n == 0 {
		t.Fatal("without the hook a second run planned nothing: Atlas no longer trips on stored predicates, the package may be obsolete")
	}
	// With the hook: nothing to do.
	if n := create(ctx, t, db, true); n != 0 {
		t.Fatalf("with the hook a second run planned %d changes", n)
	}
	// The hook does not hide a real change: a new predicate is still applied.
	tables := ticketsTable()
	tables[0].Indexes[2].Annotation.Where = "closed_at IS NOT NULL"
	withNew := map[string]string{"closed_at IS NOT NULL": "(closed_at IS NOT NULL)"}
	for k, v := range stored {
		withNew[k] = v
	}
	if n := createTables(ctx, t, db, tables, withNew); n == 0 {
		t.Fatal("a changed predicate was hidden by the hook")
	}
}

// openSchema makes a schema of its own on dsn, dropped at the end, and
// returns a pool whose connections use it.
func openSchema(ctx context.Context, t *testing.T, dsn string) *sql.DB {
	t.Helper()
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	name := fmt.Sprintf("entpartialindex_%d", time.Now().UnixNano())
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.ExecContext(context.Background(), "DROP SCHEMA "+name+" CASCADE") })
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", name)
	u.RawQuery = q.Encode()
	db, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var got string
	if err := db.QueryRowContext(ctx, "SELECT current_schema()").Scan(&got); err != nil || !strings.EqualFold(got, name) {
		t.Fatalf("current schema %q (%v), want %q", got, err, name)
	}
	return db
}

func create(ctx context.Context, t *testing.T, db *sql.DB, hook bool) int {
	t.Helper()
	if hook {
		return createTables(ctx, t, db, ticketsTable(), stored)
	}
	return createTables(ctx, t, db, ticketsTable(), nil)
}

// createTables runs Schema.Create for tables and returns how many changes
// the diff planned. A nil stored map runs without the hook.
func createTables(ctx context.Context, t *testing.T, db *sql.DB, tables []*entschema.Table, stored map[string]string) int {
	t.Helper()
	drv := entsqldrv.OpenDB(dialect.Postgres, db)
	planned := 0
	count := entschema.WithDiffHook(func(next entschema.Differ) entschema.Differ {
		return entschema.DiffFunc(func(current, desired *atlas.Schema) ([]atlas.Change, error) {
			changes, err := next.Diff(current, desired)
			planned += len(changes)
			return changes, err
		})
	})
	opts := []entschema.MigrateOption{entschema.WithForeignKeys(false), entschema.WithDropIndex(false), entschema.WithDropColumn(false)}
	if stored != nil {
		opts = append(opts, entpartialindex.WithStoredPredicates(drv, stored))
	}
	opts = append(opts, count)
	m, err := entschema.NewMigrate(drv, opts...)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Create(ctx, tables...); err != nil {
		t.Fatal(err)
	}
	return planned
}
