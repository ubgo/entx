// Package entpartialindex stops ent's auto-migration on Postgres from
// building a partial index again on every run.
//
// The trap: Atlas, which runs ent's Schema.Create, compares an index
// predicate as text (the only leniency is one pair of brackets around the
// wanted text). Postgres stores a predicate in its own spelling: casts on
// every operand, IN written as = ANY (ARRAY[...]), brackets around each
// comparison. An entsql.IndexWhere written the plain way, the way SQLite
// (often the tests' database) also parses it, never equals what Atlas reads
// back, so Atlas reports a ModifyIndex and ent drops and builds the index
// again at every start, even with WithDropIndex(false). On a large table that
// is a long lock at every deploy.
//
// The same ModifyIndex also carries a changed method, INCLUDE columns,
// storage parameters and NULLS NOT DISTINCT, so dropping "predicate-only"
// changes after the diff would hide those too. Writing the stored form into
// the schema does not work either (SQLite cannot parse the casts, and
// Postgres stores a casted IN as yet another text).
//
// The fix: before the diff, set the inspected predicate of an index back to
// the schema's text when the inspected text is the one Postgres stores for it
// (a map of stored forms the caller keeps next to its schemas). Atlas then
// judges everything else as usual: a predicate that really changed, another
// method or INCLUDE columns still put the index right.
//
// A project with partial indexes passes its map to WithStoredPredicates (or
// Hook) and tests the map without a database with MissingForms and
// MismatchedForms. A predicate Postgres stores as written (deleted_at IS
// NULL) maps to its bracketed form, which Atlas already accepts: that entry
// is a guard (a later IN or string compare fails the test until it has its
// form) and does nothing at runtime.
package entpartialindex

import (
	"regexp"
	"sort"
	"strings"

	"ariga.io/atlas/sql/postgres"
	atlas "ariga.io/atlas/sql/schema"
	"entgo.io/ent/dialect"
	entschema "entgo.io/ent/dialect/sql/schema"
)

// WithStoredPredicates is a migrate option for Schema.Create. On Postgres it
// installs Hook for the given stored forms (schema predicate -> text
// Postgres stores for it); on any other dialect it does nothing. drv is the
// driver the client was built on (an *entsql.Driver or any dialect.Driver).
func WithStoredPredicates(drv interface{ Dialect() string }, stored map[string]string) entschema.MigrateOption {
	if drv == nil || drv.Dialect() != dialect.Postgres {
		return func(*entschema.Atlas) {}
	}
	return entschema.WithDiffHook(Hook(stored))
}

// Hook is the diff hook WithStoredPredicates installs, for a caller that
// composes its own hooks (for example with entskiptable.SkipHook). It only
// touches Postgres index predicates, so it is a no-op on other dialects.
func Hook(stored map[string]string) entschema.DiffHook {
	return func(next entschema.Differ) entschema.Differ {
		return entschema.DiffFunc(func(current, desired *atlas.Schema) ([]atlas.Change, error) {
			MatchStoredPredicates(current, desired, stored)
			return next.Diff(current, desired)
		})
	}
}

// MatchStoredPredicates rewrites current in place: the predicate of an index
// that is the stored form of the same index's wanted predicate becomes the
// wanted text.
func MatchStoredPredicates(current, desired *atlas.Schema, stored map[string]string) {
	if current == nil || desired == nil {
		return
	}
	for _, dt := range desired.Tables {
		ct, ok := current.Table(dt.Name)
		if !ok {
			continue
		}
		for _, di := range dt.Indexes {
			want := indexPredicate(di.Attrs)
			if want == nil {
				continue
			}
			form, ok := stored[want.P]
			if !ok {
				continue
			}
			ci, ok := ct.Index(di.Name)
			if !ok {
				continue
			}
			if have := indexPredicate(ci.Attrs); have != nil && have.P == form {
				have.P = want.P
			}
		}
	}
}

func indexPredicate(attrs []atlas.Attr) *postgres.IndexPredicate {
	for _, a := range attrs {
		if v, ok := a.(*postgres.IndexPredicate); ok {
			return v
		}
	}
	return nil
}

// MissingForms lists, as "table.index: predicate", every partial index of
// tables (the generated migrate.Tables) whose predicate has no key in
// stored. A test fails on a non-empty result: such an index is built again on
// every Schema.Create if Postgres stores its predicate differently.
func MissingForms(tables []*entschema.Table, stored map[string]string) []string {
	var out []string
	for _, tbl := range tables {
		for _, idx := range tbl.Indexes {
			if idx.Annotation == nil || idx.Annotation.Where == "" {
				continue
			}
			if _, ok := stored[idx.Annotation.Where]; !ok {
				out = append(out, tbl.Name+"."+idx.Name+": "+idx.Annotation.Where)
			}
		}
	}
	return out
}

// PartialIndexCount is how many partial indexes tables declare (a guard
// against a test that reads the wrong tables).
func PartialIndexCount(tables []*entschema.Table) int {
	n := 0
	for _, tbl := range tables {
		for _, idx := range tbl.Indexes {
			if idx.Annotation != nil && idx.Annotation.Where != "" {
				n++
			}
		}
	}
	return n
}

// PartialPredicateCount is how many distinct predicates the partial indexes
// of tables declare: the size a complete map of stored forms has, since two
// indexes with one predicate share its entry.
func PartialPredicateCount(tables []*entschema.Table) int {
	seen := map[string]bool{}
	for _, tbl := range tables {
		for _, idx := range tbl.Indexes {
			if idx.Annotation != nil && idx.Annotation.Where != "" {
				seen[idx.Annotation.Where] = true
			}
		}
	}
	return len(seen)
}

// MismatchedForms lists every entry of stored whose value does not say the
// same as its key once the Postgres spelling is undone (NormalizePredicate),
// so a key edited without its value fails in a plain go test, without a
// database.
func MismatchedForms(stored map[string]string) []string {
	var out []string
	for want, form := range stored {
		if got, exp := NormalizePredicate(form), NormalizePredicate(want); got != exp {
			out = append(out, "stored form of "+want+" reads "+got+", want "+exp)
		}
	}
	sort.Strings(out)
	return out
}

var (
	predCast      = regexp.MustCompile(`::[a-z_]+(?: [a-z_]+)*(?:\[\])?`)
	predAnyArr2   = regexp.MustCompile(`= ANY \(\(ARRAY\[([^\]]*)\]\)\)`)
	predAnyArr1   = regexp.MustCompile(`= ANY \(ARRAY\[([^\]]*)\]\)`)
	predSpace     = regexp.MustCompile(`\s+`)
	predLogicalOp = regexp.MustCompile(`(?i)(?:^|\s)(?:AND|OR)(?:\s|$)`)
)

// NormalizePredicate undoes how Postgres spells a stored predicate: it drops
// type casts, reads = ANY (ARRAY[a, b]) as IN (a, b), and drops the
// parentheses Postgres adds around a single operand, a comparison or the
// whole expression. It keeps a group that holds AND or OR inside a larger
// expression, so a change of grouping ((a OR b) AND c against a OR (b AND c))
// stays a difference. Parentheses inside a quoted string are left alone.
func NormalizePredicate(p string) string {
	p = predCast.ReplaceAllString(p, "")
	p = predAnyArr2.ReplaceAllString(p, "IN ($1)")
	p = predAnyArr1.ReplaceAllString(p, "IN ($1)")
	return strings.TrimSpace(predSpace.ReplaceAllString(unwrap(p), " "))
}

// unwrap drops every parenthesis group of s except a group with a top-level
// AND or OR that sits inside a larger expression.
func unwrap(s string) string {
	s = strings.TrimSpace(s)
	for {
		end := matchParen(s, 0)
		if len(s) == 0 || s[0] != '(' || end != len(s)-1 {
			break
		}
		s = strings.TrimSpace(s[1:end])
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		switch s[i] {
		case '\'':
			j := i + 1
			for j < len(s) && s[j] != '\'' {
				j++
			}
			if j < len(s) {
				j++
			}
			b.WriteString(s[i:j])
			i = j
		case '(':
			end := matchParen(s, i)
			if end < 0 {
				b.WriteString(s[i:])
				return tidy(b.String())
			}
			inner := unwrap(s[i+1 : end])
			if hasLogicalOp(inner) {
				b.WriteString("(" + inner + ")")
			} else {
				b.WriteString(" " + inner + " ")
			}
			i = end + 1
		default:
			b.WriteByte(s[i])
			i++
		}
	}
	return tidy(b.String())
}

func tidy(s string) string { return strings.TrimSpace(predSpace.ReplaceAllString(s, " ")) }

// matchParen returns the index of the parenthesis closing the one at s[i], or
// -1; quoted strings are skipped.
func matchParen(s string, i int) int {
	if i >= len(s) || s[i] != '(' {
		return -1
	}
	depth := 0
	for j := i; j < len(s); j++ {
		switch s[j] {
		case '\'':
			for j++; j < len(s) && s[j] != '\''; j++ {
			}
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return -1
}

// hasLogicalOp reports whether s has an AND or OR outside parentheses and
// quotes (s is already unwrapped, so a kept group counts as one token).
func hasLogicalOp(s string) bool {
	var top strings.Builder
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'':
			for i++; i < len(s) && s[i] != '\''; i++ {
			}
			top.WriteByte('x')
		case '(':
			depth++
		case ')':
			depth--
		default:
			if depth == 0 {
				top.WriteByte(s[i])
			}
		}
	}
	return predLogicalOp.MatchString(top.String())
}
