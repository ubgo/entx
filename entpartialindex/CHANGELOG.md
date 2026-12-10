# Changelog

All notable changes to the `entpartialindex` package will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.1.0] - 2026-12-10

### Added

- `WithStoredPredicates` and `Hook`: a migration `DiffHook` that sets an inspected Postgres index predicate back to the schema's text when it is exactly the stored form the caller mapped it to, so `Schema.Create` plans no change for a partial index that is already right, and still applies a predicate, method or `INCLUDE` change that is real.
- `MissingForms`, `MismatchedForms`, `PartialIndexCount`, `PartialPredicateCount` and `NormalizePredicate`: check the map of stored forms in a plain go test, without a database.
- A Postgres test (`ENTPARTIALINDEX_POSTGRES_DSN`) that shows the rebuild without the hook and none with it.

Why: a project declaring `entsql.IndexWhere("status IN ('open', 'waiting')")` saw every start drop and build the index again, because Postgres stores the predicate with casts and `= ANY (ARRAY[...])` and Atlas compares it as text. Two projects carried their own copy of this fix; this package is the shared one.
