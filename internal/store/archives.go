package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// KeptArchive is the backup of a deleted database (Phase 29b).
type KeptArchive struct {
	ID, DatabaseID, Name, Engine, Version, Project, Environment string
	EndpointID, Bucket, Prefix, AppDB                           string
	KeyEnc                                                      []byte
	DeletedAt                                                   time.Time
}

const keptCols = `SELECT id, database_id, name, engine, version, project, environment, endpoint_id, bucket, prefix, app_db, key_enc, deleted_at FROM kept_archives`

// AddKeptArchive records one; a place already kept for the database is left
// as it is.
func (s *Store) AddKeptArchive(ctx context.Context, k KeptArchive) error {
	_, err := s.W.ExecContext(ctx, `INSERT INTO kept_archives (id, database_id, name, engine, version, project, environment, endpoint_id, bucket, prefix, app_db, key_enc, deleted_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (database_id, endpoint_id, bucket, prefix) DO NOTHING`,
		k.ID, k.DatabaseID, k.Name, k.Engine, k.Version, k.Project, k.Environment, k.EndpointID, k.Bucket, k.Prefix, k.AppDB, k.KeyEnc, k.DeletedAt.Unix())
	return err
}

func scanKept(r interface{ Scan(...any) error }) (KeptArchive, error) {
	var k KeptArchive
	var at int64
	err := r.Scan(&k.ID, &k.DatabaseID, &k.Name, &k.Engine, &k.Version, &k.Project, &k.Environment, &k.EndpointID, &k.Bucket, &k.Prefix, &k.AppDB, &k.KeyEnc, &at)
	k.DeletedAt = time.Unix(at, 0).UTC()
	return k, err
}

// StampKeptArchives sets when a database was deleted on all its records.
func (s *Store) StampKeptArchives(ctx context.Context, databaseID string, at time.Time) error {
	_, err := s.W.ExecContext(ctx, `UPDATE kept_archives SET deleted_at = ? WHERE database_id = ?`, at.Unix(), databaseID)
	return err
}

// KeptArchives lists those of deleted databases, the most recently deleted
// first. Records of a database that still exists (places it archived to
// before) are not shown until it is deleted.
func (s *Store) KeptArchives(ctx context.Context) ([]KeptArchive, error) {
	rows, err := s.R.QueryContext(ctx, keptCols+` WHERE database_id NOT IN (SELECT id FROM databases) ORDER BY deleted_at DESC, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KeptArchive
	for rows.Next() {
		k, err := scanKept(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (s *Store) KeptArchive(ctx context.Context, id string) (KeptArchive, error) {
	k, err := scanKept(s.R.QueryRowContext(ctx, keptCols+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return k, ErrNotFound
	}
	return k, err
}

func (s *Store) DeleteKeptArchive(ctx context.Context, id string) error {
	return s.execOne(ctx, `DELETE FROM kept_archives WHERE id = ?`, id)
}
