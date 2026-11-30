package index

import (
	"database/sql"
	"fmt"

	_ "modernc.org/sqlite"

	"mediad/internal/errorsx"
)

// Store is the incremental content-index backed by embedded SQLite. All
// writes happen inside transactions so an interrupted process leaves no
// half-written asset rows.
type Store struct {
	db *sql.DB
}

// AssetRow is one indexed asset with its two independent digests and the
// cached output identity.
type AssetRow struct {
	Kind              string
	AssetKey          string
	ContentSHA        string
	EncapsulationSHA  string
	OutputSHA         string
	DepsJSON          string
	ProcessorVersion  string
}

// Open opens (creating the schema if needed) the index database at dsn.
// The busy timeout and WAL make concurrent demo resumes deterministic on
// a local file.
func Open(dsn string) (*Store, error) {
	db, err := sql.Open("sqlite", dsn+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, errorsx.Wrap(errorsx.CatStorage, dsn, -1, err)
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		return nil, err
	}
	return s, nil
}

// Close releases the database handle.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS assets (
			kind TEXT NOT NULL,
			asset_key TEXT NOT NULL,
			content_sha TEXT NOT NULL,
			encapsulation_sha TEXT NOT NULL,
			output_sha TEXT NOT NULL DEFAULT '',
			deps_json TEXT NOT NULL DEFAULT '[]',
			processor_version TEXT NOT NULL,
			updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
			PRIMARY KEY(kind, asset_key)
		)`,
		`CREATE TABLE IF NOT EXISTS task_runs (
			task_key TEXT PRIMARY KEY,
			state TEXT NOT NULL,
			stage TEXT NOT NULL DEFAULT '',
			input_sha TEXT NOT NULL,
			params_canonical TEXT NOT NULL,
			manifest_sha TEXT NOT NULL DEFAULT '',
			reused INTEGER NOT NULL DEFAULT 0,
			recomputed INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
		)`,
		`CREATE TABLE IF NOT EXISTS stage_checkpoints (
			task_key TEXT NOT NULL,
			stage TEXT NOT NULL,
			stage_status TEXT NOT NULL,
			result_sha TEXT NOT NULL,
			reason TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
			PRIMARY KEY(task_key, stage)
		)`,
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return errorsx.Wrap(errorsx.CatStorage, "", -1, fmt.Errorf("migrate: %w", err))
		}
	}
	return nil
}

// LookupAsset returns the stored asset and ok=false when no row exists.
func (s *Store) LookupAsset(kind, key string) (AssetRow, bool, error) {
	var row AssetRow
	err := s.db.QueryRow(
		`SELECT kind, asset_key, content_sha, encapsulation_sha, output_sha,
		        deps_json, processor_version
		 FROM assets WHERE kind=? AND asset_key=?`, kind, key).
		Scan(&row.Kind, &row.AssetKey, &row.ContentSHA, &row.EncapsulationSHA,
			&row.OutputSHA, &row.DepsJSON, &row.ProcessorVersion)
	if err == sql.ErrNoRows {
		return AssetRow{}, false, nil
	}
	if err != nil {
		return AssetRow{}, false, errorsx.Wrap(errorsx.CatStorage, key, -1, err)
	}
	return row, true, nil
}

// UpsertAsset inserts or replaces an asset row in one atomic statement.
func (s *Store) UpsertAsset(row AssetRow) error {
	_, err := s.db.Exec(
		`INSERT INTO assets(kind, asset_key, content_sha, encapsulation_sha,
			output_sha, deps_json, processor_version)
		 VALUES(?,?,?,?,?,?,?)
		 ON CONFLICT(kind, asset_key) DO UPDATE SET
			content_sha=excluded.content_sha,
			encapsulation_sha=excluded.encapsulation_sha,
			output_sha=excluded.output_sha,
			deps_json=excluded.deps_json,
			processor_version=excluded.processor_version,
			updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')`,
		row.Kind, row.AssetKey, row.ContentSHA, row.EncapsulationSHA,
		row.OutputSHA, row.DepsJSON, row.ProcessorVersion)
	if err != nil {
		return errorsx.Wrap(errorsx.CatStorage, row.AssetKey, -1, err)
	}
	return nil
}

// InvalidateByDeps removes assets depending (directly or transitively) on
// any of the changed keys. The sweep repeats inside one transaction until
// no further dependent rows remain, so an N-level dependency chain is
// invalidated together while unrelated assets survive.
func (s *Store) InvalidateByDeps(changedKeys []string) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, errorsx.Wrap(errorsx.CatStorage, "", -1, err)
	}
	defer tx.Rollback()
	pending := append([]string(nil), changedKeys...)
	var removed int64
	for len(pending) > 0 {
		key := pending[0]
		pending = pending[1:]
		rows, err := tx.Query(
			`SELECT asset_key FROM assets WHERE deps_json LIKE ?`, "%\""+key+"\"%")
		if err != nil {
			return 0, errorsx.Wrap(errorsx.CatStorage, key, -1, err)
		}
		var cascade []string
		for rows.Next() {
			var dependent string
			if err := rows.Scan(&dependent); err != nil {
				rows.Close()
				return 0, errorsx.Wrap(errorsx.CatStorage, key, -1, err)
			}
			cascade = append(cascade, dependent)
		}
		rows.Close()
		for _, dependent := range cascade {
			res, err := tx.Exec(`DELETE FROM assets WHERE asset_key=?`, dependent)
			if err != nil {
				return 0, errorsx.Wrap(errorsx.CatStorage, dependent, -1, err)
			}
			n, _ := res.RowsAffected()
			removed += n
			pending = append(pending, dependent)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, errorsx.Wrap(errorsx.CatStorage, "", -1, err)
	}
	return removed, nil
}

// CountAssets returns the number of stored asset rows (test/debug helper).
func (s *Store) CountAssets() (int, error) {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM assets`).Scan(&n); err != nil {
		return 0, errorsx.Wrap(errorsx.CatStorage, "", -1, err)
	}
	return n, nil
}
