-- +goose Up
-- The backups of deleted databases (Phase 29b): where they are and the key
-- that opens them, sealed with the master key. Kept until purged, so a
-- database deleted by mistake can still be restored.
CREATE TABLE kept_archives (
    id          TEXT PRIMARY KEY,
    database_id TEXT NOT NULL,
    name        TEXT NOT NULL,
    engine      TEXT NOT NULL,
    version     TEXT NOT NULL,
    project     TEXT NOT NULL DEFAULT '',
    environment TEXT NOT NULL DEFAULT '',
    endpoint_id TEXT NOT NULL,
    bucket      TEXT NOT NULL,
    prefix      TEXT NOT NULL,
    app_db      TEXT NOT NULL DEFAULT '', -- PostgreSQL: the app database's name
    key_enc     BLOB NOT NULL,
    deleted_at  INTEGER NOT NULL,
    -- One record for each place a database left backups in.
    UNIQUE (database_id, endpoint_id, bucket, prefix)
);

-- +goose Down
DROP TABLE kept_archives;
