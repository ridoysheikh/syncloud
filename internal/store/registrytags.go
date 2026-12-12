package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// RegistryTag is what a tag in the built-in registry was last known to point
// to.
type RegistryTag struct {
	Repository string
	Tag        string
	Digest     string    // "" = unknown
	SeenAt     time.Time // when Digest was learnt, from a push or a lookup
	AskedAt    time.Time // when the registry was last asked
}

// recordRegistryTag notes that repo:tag pointed to digest at at. Something
// older than what is recorded changes nothing.
func recordRegistryTag(ctx context.Context, db execer, repo, tag, digest string, at time.Time) error {
	_, err := db.ExecContext(ctx, `INSERT INTO registry_tags (repository, tag, digest, seen_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (repository, tag) DO UPDATE SET digest = excluded.digest, seen_at = excluded.seen_at
		WHERE excluded.seen_at >= registry_tags.seen_at`, repo, tag, digest, at.UnixMilli())
	return err
}

// RecordRegistryTag records the answer of a registry lookup begun at at.
func (s *Store) RecordRegistryTag(ctx context.Context, repo, tag, digest string, at time.Time) error {
	return recordRegistryTag(ctx, s.W, repo, tag, digest, at)
}

// MarkRegistryTagAsked notes that the registry is being asked about repo:tag.
func (s *Store) MarkRegistryTagAsked(ctx context.Context, repo, tag string, at time.Time) error {
	_, err := s.W.ExecContext(ctx, `INSERT INTO registry_tags (repository, tag, asked_at) VALUES (?, ?, ?)
		ON CONFLICT (repository, tag) DO UPDATE SET asked_at = excluded.asked_at`, repo, tag, at.UnixMilli())
	return err
}

// RegistryTag returns the record of repo:tag; ErrNotFound when there is none.
func (s *Store) RegistryTag(ctx context.Context, repo, tag string) (RegistryTag, error) {
	t := RegistryTag{Repository: repo, Tag: tag}
	var seen, asked int64
	err := s.R.QueryRowContext(ctx, `SELECT digest, seen_at, asked_at FROM registry_tags WHERE repository = ? AND tag = ?`, repo, tag).
		Scan(&t.Digest, &seen, &asked)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	t.SeenAt, t.AskedAt = time.UnixMilli(seen).UTC(), time.UnixMilli(asked).UTC()
	return t, err
}
