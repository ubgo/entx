package entpartialindex

import (
	"testing"

	"ariga.io/atlas/sql/postgres"
	atlas "ariga.io/atlas/sql/schema"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/dialect/sql/schema"
)

func TestNormalizePredicate(t *testing.T) {
	for in, want := range map[string]string{
		"((status)::text = ANY ((ARRAY['open'::character varying, 'rejected'::character varying])::text[]))": "status IN 'open', 'rejected'",
		"((assigned_to)::text <> ''::text)":                                                            "assigned_to <> ''",
		"status IN ('open', 'rejected')":                                                                     "status IN 'open', 'rejected'",
		"(revoked_at IS NULL)":                                                                               "revoked_at IS NULL",
		"a = 'x (y)' AND (b = 1)":                                                                            "a = 'x (y)' AND b = 1",
	} {
		if got := NormalizePredicate(in); got != want {
			t.Errorf("NormalizePredicate(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMismatchedForms(t *testing.T) {
	ok := map[string]string{"status = 'open'": "((status)::text = 'open'::text)", "x IS NULL": "(x IS NULL)"}
	if got := MismatchedForms(ok); len(got) != 0 {
		t.Fatalf("matching forms reported: %v", got)
	}
	bad := map[string]string{"status = 'open'": "((status)::text = 'closed'::text)"}
	if got := MismatchedForms(bad); len(got) != 1 {
		t.Fatalf("a key edited without its value was not reported: %v", got)
	}
}

func TestMissingForms(t *testing.T) {
	tbl := &entschema.Table{Name: "t", Indexes: []*entschema.Index{
		{Name: "i1", Annotation: &entsql.IndexAnnotation{Where: "a IS NULL"}},
		{Name: "i2", Annotation: &entsql.IndexAnnotation{Where: "b IN ('x')"}},
		{Name: "i3"},
	}}
	got := MissingForms([]*entschema.Table{tbl}, map[string]string{"a IS NULL": "(a IS NULL)"})
	if len(got) != 1 || got[0] != "t.i2: b IN ('x')" {
		t.Fatalf("MissingForms = %v", got)
	}
	if n := PartialIndexCount([]*entschema.Table{tbl}); n != 2 {
		t.Fatalf("PartialIndexCount = %d, want 2", n)
	}
}

func TestMatchStoredPredicates(t *testing.T) {
	mk := func(p string) *atlas.Schema {
		tbl := atlas.NewTable("t")
		tbl.AddIndexes(atlas.NewIndex("i").AddAttrs(&postgres.IndexPredicate{P: p}))
		return atlas.New("public").AddTables(tbl)
	}
	stored := map[string]string{"s IN ('a')": "((s)::text = ANY ((ARRAY['a'::character varying])::text[]))"}
	pred := func(s *atlas.Schema) string {
		tbl, _ := s.Table("t")
		return indexPredicate(tbl.Indexes[0].Attrs).P
	}
	// the stored form of the wanted predicate is set back to the wanted text
	cur := mk(stored["s IN ('a')"])
	MatchStoredPredicates(cur, mk("s IN ('a')"), stored)
	if got := pred(cur); got != "s IN ('a')" {
		t.Errorf("matching stored form not rewritten: %q", got)
	}
	// a predicate that really differs is left for Atlas to see
	cur = mk("((s)::text = 'z'::text)")
	MatchStoredPredicates(cur, mk("s IN ('a')"), stored)
	if got := pred(cur); got != "((s)::text = 'z'::text)" {
		t.Errorf("different predicate rewritten: %q", got)
	}
	MatchStoredPredicates(nil, nil, stored) // no panic
}

// A change of grouping is a difference: Postgres reads (a OR b) AND c and
// a OR (b AND c) as two predicates, so a stored form that only differs in its
// brackets must not pass for the key.
func TestNormalizePredicateKeepsGrouping(t *testing.T) {
	if NormalizePredicate("(a OR b) AND c") == NormalizePredicate("a OR (b AND c)") {
		t.Fatal("(a OR b) AND c and a OR (b AND c) normalize to the same text")
	}
	// the same grouping in the Postgres spelling is still the key's text
	key := "a = 'x' AND (b = 'y' OR c = 'z')"
	same := "(((a)::text = 'x'::text) AND (((b)::text = 'y'::text) OR ((c)::text = 'z'::text)))"
	other := "((((a)::text = 'x'::text) AND ((b)::text = 'y'::text)) OR ((c)::text = 'z'::text))"
	if got, want := NormalizePredicate(same), NormalizePredicate(key); got != want {
		t.Errorf("stored form with the same grouping reads %q, want %q", got, want)
	}
	if got, want := NormalizePredicate(other), NormalizePredicate(key); got == want {
		t.Errorf("stored form with another grouping reads %q, the same as the key", got)
	}
	if got := MismatchedForms(map[string]string{key: same}); len(got) != 0 {
		t.Errorf("same grouping reported: %v", got)
	}
	if got := MismatchedForms(map[string]string{key: other}); len(got) != 1 {
		t.Errorf("another grouping not reported: %v", got)
	}
	if got := MismatchedForms(map[string]string{"(a OR b) AND c": "((a OR b) AND c)", "a OR (b AND c)": "((a OR b) AND c)"}); len(got) != 1 {
		t.Errorf("swapped grouping not reported exactly once: %v", got)
	}
}
